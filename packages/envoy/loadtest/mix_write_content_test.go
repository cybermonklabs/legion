package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	contentFirst = "# Design\n\nThe lane's owner is dispatch://ED-1.\n\n" + editAskBlock +
		"\n\n:::requirement{#keep-jobs}\nThe service keeps each job it acknowledged, as dispatch://ED-1 asks.\n:::\n\nThe service reads the queue.\n"
	contentQuiet = "# Notes\n\nThe quiet lane holds nothing.\n"
)

var contentSecond = strings.Replace(contentFirst, "The service reads the queue.",
	"The service drains the queue, as [its plan](dispatch://ED-2/artifact/plan-md) says.\n\n"+
		":::check{#jobs-kept surface=\"cli\" run=\"go test ./...\" negative_control=\"It fails.\"}\nThe tests of dispatch://ED-3 pass.\n:::", 1)

type contentCopy struct {
	targetCopy
	source  mixSource
	design  string
	written map[int]string
	stop    func()
}

// writeContentCopy's server settles no document before it stops. A settle that comes due between two
// replayed writes gives a document one more version, which names the document that first asked the same
// question, and the tests would count that version as the replay's.
func writeContentCopy(t *testing.T) contentCopy {
	t.Helper()
	database := storetest.Open(t)
	handler, stop := newStoppableEditTestServer(t, database, 0, time.Hour)
	t.Cleanup(stop)
	c := contentCopy{targetCopy: targetCopy{handler: handler, database: database}, written: map[int]string{}, stop: stop}
	c.server = httptest.NewServer(c.handler)
	t.Cleanup(c.server.Close)
	ctx := context.Background()
	c.url = isolatedTestDatabaseURL(t, ctx, database)
	writer := sessionActor("ses-writer")
	post := func(path, person string, body map[string]any) []byte {
		t.Helper()
		if person == "" {
			body["actor"] = writer
		}
		return editTestOK(t, c.handler, http.MethodPost, path, person, body)
	}
	idOf := func(answer []byte) string {
		t.Helper()
		var made struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(answer, &made); err != nil || made.ID == "" {
			t.Fatalf("read the id of %.200s: %v", answer, err)
		}
		return made.ID
	}
	post("/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
	for i, title := range []string{"Name the lane", "Drain the queue", "Size the pool"} {
		post("/api/v1/issues", "", map[string]any{"project": "ED", "title": title, "spec": fmt.Sprintf("# Spec\n\nPart %d.\n", i+1)})
	}
	post("/api/v1/issues/ED-3/artifacts", "", map[string]any{"name": "quiet.md", "content": contentQuiet})
	post("/api/v1/issues/ED-3/artifacts", "", map[string]any{"name": "quiet.md", "content": contentQuiet + "\nNothing at all.\n"})
	post("/api/v1/issues/ED-3/comments", "", map[string]any{"body": "Quiet words."})
	for _, table := range []string{"artifact_versions", "comments", "events"} {
		if _, err := database.Pool.Exec(ctx, `update `+table+` set created_at = created_at - interval '3 days'`); err != nil {
			t.Fatal(err)
		}
	}

	post("/api/v1/issues/ED-2/artifacts", "", map[string]any{"name": "plan.md", "content": "# Plan\n\n:::plan_task{#drain steps=\"planner implementer\"}\nDrain it for dispatch://ED-1.\n:::\n"})
	for i, text := range []string{contentFirst, contentSecond} {
		post("/api/v1/issues/ED-2/artifacts", "", map[string]any{"name": "design.md", "content": text})
		c.design = c.value(t, `select id::text from artifacts where issue_key = 'ED-2' and slug = 'design-md'`)
		c.written[i+1] = c.documentRows(t, c.design)
	}
	if c.written[1] == c.written[2] {
		t.Fatalf("UNKNOWN: both versions of the design leave the rows %s", c.written[1])
	}
	for _, size := range []int{321, 654} {
		contentType, payload, err := requestPayload(mixUpload{Name: "trace.bin", Actor: writer, Size: size})
		if err != nil {
			t.Fatal(err)
		}
		if res := newAPI(c.server.URL, mixAgentToken, 1).send(ctx, http.MethodPost, "/api/v1/issues/ED-2/artifacts", who{}, contentType, payload, "", sendOptions{}); !res.ok() {
			t.Fatalf("the day's file was answered %d: %s", res.status, res.body)
		}
	}
	root := idOf(post("/api/v1/issues/ED-2/comments", "", map[string]any{"body": "See dispatch://ED-1 and [the design](dispatch://ED-2/artifact/design-md).\n\n- one\n- two"}))
	post("/api/v1/issues/ED-2/comments", "", map[string]any{"body": "It waits on dispatch://ED-3.", "reply_to": root})
	post("/api/v1/issues/ED-2/comments", "", map[string]any{"body": "Ask [Alice](dispatch://person/alice@example.com) about dispatch://ED-1."})
	byPerson := idOf(post("/api/v1/issues/ED-2/comments", "alice", map[string]any{"body": "Which lane of dispatch://ED-1?"}))
	post("/api/v1/issues/ED-2/comments", "", map[string]any{"body": "The lane of dispatch://ED-1.", "reply_to": byPerson})
	post("/api/v1/issues/ED-2/comments", "", map[string]any{"body": "Take dispatch://ED-3 and dispatch://ED-1 next.", "mentions": []map[string]string{{"target": "session:ses-reader"}}, "delivery": "btw"})
	for _, change := range []map[string]any{{"status": "in_progress"}, {"priority": 2}, {"labels": []string{"queue"}}, {"parent": "ED-1"}} {
		change["actor"] = writer
		editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/ED-2", "", change)
	}
	now := time.Now().UTC()
	c.source = mixSource{From: now.Add(-time.Hour), To: now.Add(time.Hour)}
	return c
}

func (c targetCopy) documentRows(t *testing.T, id string) string {
	t.Helper()
	return c.value(t, `select jsonb_build_object(
		'references', (select coalesce(jsonb_agg(to_kind || ' ' || to_id order by to_kind, to_id), '[]') from refs where from_kind = 'artifact' and from_id = $1::text),
		'blocks', (select coalesce(jsonb_object_agg(type, n), '{}') from (select type, count(*) n from document_blocks where artifact_id = $1::text::uuid group by type) b),
		'links', (select count(*) from block_refs where artifact_id = $1::text::uuid))::text`, id)
}

func (c contentCopy) replayOf(t *testing.T, rec copyRecord, routes ...mixRoute) (*mixRun, *mixDrawer) {
	t.Helper()
	mr, _ := c.drawerOn(t, mixDocument{Schema: mixSchema, Source: c.source, Routes: routes}, rec)
	mr.setup.registered = 1
	var marker int64
	return mr, newMixDrawer(mr.setup, []string{traceSession}, 7159, func() int64 { marker++; return marker })
}

func contentRecord() copyRecord {
	return copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
}

func contentRoute(mount, hole, key string, distinct int) mixRoute {
	route := targetRoute(mount, accesslog.KindSession, landing)
	route.Keys = []mixKeySpread{{Hole: hole, Distinct: distinct, RestWeight: 0.5, Top: []mixKeyWeight{{Key: key, Weight: 0.5}}}}
	return route
}

func (c contentCopy) land(t *testing.T, mr *mixRun, d *mixDrawer, r *rand.Rand) mixRequest {
	t.Helper()
	req, held := d.draw(r)
	if !held {
		t.Fatalf("the replay drew no target of %s", req.entry.Name)
	}
	keys := c.value(t, `select count(*)::text from request_keys`)
	recs := newCollector[reqRec](1)
	mr.send(context.Background(), newAPI(c.server.URL, mixAgentToken, 1), req, true, recs)
	if sent := recs.snapshot(); len(sent) != 1 || sent[0].status/100 != 2 {
		t.Fatalf("%s %s was answered %+v, want one 2xx", req.method, req.path, sent)
	}
	if mount := req.entry.Method + " " + req.entry.Route; mount != mixPatchRoute {
		if increased := c.value(t, `select (count(*) = $1::int + 1)::text from request_keys where status between 200 and 299`, keys); increased != "true" {
			t.Fatalf("%s left no fresh successful request key", mount)
		}
	}
	if mount := req.entry.Method + " " + req.entry.Route; mount != editRoute {
		marker := markerTag(7159, req.marker)
		if n := c.value(t, `select count(*)::text from events where payload::text like '%' || $1 || '%'`, marker); n == "0" {
			t.Fatalf("%s committed no event with its marker", mount)
		}
	}
	return req
}

func TestAReplayedUploadWritesTheRowsOfTheDaysDocuments(t *testing.T) {
	t.Parallel()
	c := writeContentCopy(t)
	route := contentRoute(mixUploadRoute, "key", "ED-2", 3)
	route.Statuses = map[string]float64{"2xx": 5}
	mr, d := c.replayOf(t, contentRecord(), route)
	r := rand.New(rand.NewPCG(3, 9))
	plan := c.documentRows(t, c.value(t, `select id::text from artifacts where issue_key = 'ED-2' and slug = 'plan-md'`))
	version, holds := 2, 2
	files, documents, versions := 0, 0, 0
	for i := range 40 {
		if i%10 == 9 && i < 39 {
			time.Sleep(3 * time.Second)
		}
		made := c.value(t, `select count(*)::text from artifacts where kind = 'doc'`)
		req := c.land(t, mr, d, r)
		if !strings.HasPrefix(req.path, "/api/v1/issues/ED-2/") {
			t.Fatalf("an upload went to %s, want the one issue that holds the day's uploads", req.path)
		}
		newest, _ := newestVersion(t, c.database.Pool, c.design)
		switch {
		case newest != version:
			versions++
			holds = 3 - holds
			if got := c.documentRows(t, c.design); newest != version+1 || got != c.written[holds] {
				t.Fatalf("a replayed version left version %d (from %d) with the rows\n%s\nwant those of the day's version %d\n%s", newest, version, got, holds, c.written[holds])
			}
			version = newest
		case c.value(t, `select count(*)::text from artifacts where kind = 'doc'`) != made:
			documents++
			got := c.documentRows(t, c.value(t, `select id::text from artifacts where kind = 'doc' order by created_at desc, id limit 1`))
			if got != c.written[1] && got != plan {
				t.Fatalf("a replayed document left the rows\n%s\nwant those of the day's design\n%s\nor plan\n%s", got, c.written[1], plan)
			}
		default:
			files++
		}
	}
	again := c.value(t, `select (count(*) - 2)::text from artifact_versions v join artifacts a on a.id = v.artifact_id where a.name = 'trace.bin'`)
	if files == 0 || documents == 0 || versions == 0 || again == "0" {
		t.Errorf("40 replayed uploads made %d files, %s of them new versions, %d documents and %d versions of a document, want some of each", files, again, documents, versions)
	}
	if quiet := c.value(t, `select count(*)::text from artifact_versions v join artifacts a on a.id = v.artifact_id where a.slug = 'quiet-md'`); quiet != "2" {
		t.Errorf("the document nobody wrote that day holds %s versions, want its two", quiet)
	}
}

func TestAReplayedEditWritesTheRowsOfADocumentOfTheDay(t *testing.T) {
	t.Parallel()
	c := writeContentCopy(t)
	mr, d := c.replayOf(t, contentRecord(), contentRoute(editRoute, "id", "00000000-0000-4000-8000-000000000001", 9))
	r := rand.New(rand.NewPCG(3, 9))
	holds := 2
	for i := range 8 {
		req := c.land(t, mr, d, r)
		if id := pathID("/api/v1/artifacts/{id}/edits", req.path); id != c.design {
			t.Fatalf("replayed edit %d went to %s, want the document the day wrote again, %s", i+1, id, c.design)
		}
		holds = 3 - holds
		if got := c.documentRows(t, c.design); got != c.written[holds] {
			t.Fatalf("replayed edit %d left the rows\n%s\nwant those of the day's version %d\n%s", i+1, got, holds, c.written[holds])
		}
		if n := c.value(t, `select count(*)::text from events where type = 'artifact.version' and payload::text like '%' || $1 || '%'`, markerTag(7159, req.marker)); n != "1" {
			t.Errorf("replayed edit %d committed %s version events with its marker, want one", i+1, n)
		}
	}
	if n := mr.setup.edits.counts(); n.Guarded == 0 || n.NotLanded != 0 {
		t.Errorf("the replayed edits' counts are %+v, want some that name their document's token and none refused", n)
	}
}

func TestAReplayedCommentWritesTheReferencesOfTheDaysComments(t *testing.T) {
	t.Parallel()
	c := writeContentCopy(t)
	mr, d := c.replayOf(t, contentRecord(), contentRoute(mixCommentRoute, "key", "ED-2", 3))
	r := rand.New(rand.NewPCG(3, 9))
	const (
		named    = `select count(*)::text from item_person_mentions`
		newest   = `select id::text from comments order by created_at desc, id limit 1`
		rowsOf   = `select coalesce(string_agg(to_kind || ' ' || to_id, ', ' order by to_kind, to_id), '') from refs where from_kind = 'comment' and from_id = $1`
		answered = `select coalesce(author->>'kind', '') from comments where id = (select reply_to from comments where id = $1::uuid)`
	)
	people := c.value(t, named)
	want := map[string]bool{}
	for _, body := range []string{"See dispatch://ED-1%", "It waits%", "Which lane%", "Take%"} {
		want[c.value(t, rowsOf, c.value(t, `select id::text from comments where body like $1`, body))] = true
	}
	got, replies := map[string]bool{}, 0
	for range 30 {
		req := c.land(t, mr, d, r)
		id := c.value(t, newest)
		rows := c.value(t, rowsOf, id)
		if !want[rows] {
			t.Fatalf("a replayed comment wrote the references %q, want those of a comment of the day, one of %v", rows, slices.Sorted(maps.Keys(want)))
		}
		got[rows] = true
		if _, reply := req.body.(map[string]any)["reply_to"]; reply {
			replies++
			if kind := c.value(t, answered, id); kind != "session" {
				t.Fatalf("a replayed comment answers a comment of a %q", kind)
			}
		}
	}
	if len(got) != len(want) || replies == 0 {
		t.Errorf("30 replayed comments wrote the references of %d of the day's %d comments, %d of them answers", len(got), len(want), replies)
	}
	if now := c.value(t, named); now != people {
		t.Errorf("the replayed comments raised the people named from %s to %s", people, now)
	}
	const delivered = `select count(*)::text from comment_deliveries d join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target where d.target = $1 and d.delivery = 'btw'`
	if ours, theirs := c.value(t, delivered, "session:"+traceSession), c.value(t, delivered, "session:ses-reader"); ours == "0" || theirs != "1" {
		t.Errorf("the replayed comments name the run's session %s times and the copy's %s times in all, want some and the day's one", ours, theirs)
	}
}

func TestAReplayedIssueChangeChangesTheFieldsOfTheDaysChanges(t *testing.T) {
	t.Parallel()
	c := writeContentCopy(t)
	mr, d := c.replayOf(t, contentRecord(), contentRoute(mixPatchRoute, "key", "ED-2", 3))
	r := rand.New(rand.NewPCG(3, 9))
	const state = `select jsonb_build_object('status', status, 'priority', priority, 'labels', labels, 'parent', parent_key)::text from issues where key = 'ED-2'`
	before := c.value(t, state)
	children := c.value(t, `select count(*)::text from events where issue_key = 'ED-1' and type in ('child.status', 'child.added', 'child.removed')`)
	changed := map[string]int{}
	seen := map[string]bool{before: true}
	for range 60 {
		req := c.land(t, mr, d, r)
		if req.path != "/api/v1/issues/ED-2" {
			t.Fatalf("a change went to %s, want the one issue the day changed", req.path)
		}
		var fields []string
		if err := json.Unmarshal([]byte(c.value(t, `select (payload->'changed')::text from events where issue_key = 'ED-2' and type = 'issue.updated' order by seq desc limit 1`)), &fields); err != nil {
			t.Fatal(err)
		}
		for _, field := range fields {
			changed[field]++
		}
		seen[c.value(t, state)] = true
	}
	for _, field := range []string{"title", "status", "priority", "labels", "parent"} {
		if changed[field] == 0 {
			t.Errorf("60 replayed changes changed %v, never the %s the day changed", changed, field)
		}
	}
	if closed := c.value(t, `select count(*)::text from events where type = 'issue.closed'`); closed != "0" {
		t.Errorf("the replayed changes closed an issue %s times", closed)
	}
	if now := c.value(t, `select count(*)::text from events where issue_key = 'ED-1' and type in ('child.status', 'child.added', 'child.removed')`); now == children {
		t.Error("the replayed changes wrote no event on the issue's parent")
	}
	if len(seen) < 3 {
		t.Errorf("the replayed changes left the issue in %d states, want its own and others", len(seen))
	}
}

func TestAReplayedWriteOfAReplicaNamesItsOwnItems(t *testing.T) {
	t.Parallel()
	c := writeContentCopy(t)
	c.stop()
	c.server.Close()
	rec, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, c.database), copyOptions{Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	rec.TimeShiftSeconds = 0
	rec.Source.Kind = copySourceDump
	c.handler = newEditTestServer(t, c.database, 0)
	c.server = httptest.NewServer(c.handler)
	t.Cleanup(c.server.Close)
	uploads := contentRoute(mixUploadRoute, "key", "ED-2", 3)
	mr, d := c.replayOf(t, *rec, uploads, contentRoute(mixCommentRoute, "key", "ED-2", 3))
	span := 0
	for _, p := range rec.ProjectSpans {
		if p.Project == "ED" {
			span = p.Issues
		}
	}
	twin, twinIssue := copyReplicaID(c.design, 1), fmt.Sprintf("ED-%d", 2+span)
	r := rand.New(rand.NewPCG(3, 9))
	before := map[string]int{}
	for _, id := range []string{c.design, twin} {
		before[id], _ = newestVersion(t, c.database.Pool, id)
	}
	for range 60 {
		c.land(t, mr, d, r)
	}
	for id, version := range before {
		if now, _ := newestVersion(t, c.database.Pool, id); now == version {
			t.Errorf("60 writes left the document %s at version %d: one replica's versions went to the other", id, now)
		}
	}
	answers := c.value(t, `select count(*)::text from comments c join comments r on r.id = c.reply_to where c.body like 'lgm%' and c.issue_key = $1 and r.issue_key = c.issue_key`, twinIssue)
	if answers == "0" {
		t.Errorf("no replayed comment of %s answers a comment of its own", twinIssue)
	}
}

func TestARecordNamesTheWritesWhoseContentTheCopyDoesNotHold(t *testing.T) {
	t.Parallel()
	c := writeContentCopy(t)
	routes := []mixRoute{contentRoute(mixUploadRoute, "key", "ED-2", 3), contentRoute(mixCommentRoute, "key", "ED-2", 3),
		contentRoute(mixPatchRoute, "key", "ED-2", 3), contentRoute(editRoute, "id", c.design, 1)}
	mr, _ := c.replayOf(t, contentRecord(), routes...)
	held := mr.record(nil, nil, nil, mixSocketCounts{}).WriteContent
	for _, route := range routes {
		mount := route.Method + " " + route.Route
		if got := held[mount]; got.Rows == 0 || got.Fallback != "" || got.Of != mixUploadsOfDay {
			t.Errorf("the record of %s is %+v, want rows of the mix's day and no fallback", mount, got)
		}
	}
	if got := held[mixCommentRoute]; got.LeftOut != 2 {
		t.Errorf("the record leaves out %d comments of the day, want the 2 that name or answer a person", got.LeftOut)
	}
	for _, recorded := range []map[string]mixWriteContent{held, planMix(mr.setup, time.Second, 1).WriteContent} {
		for _, mount := range []string{mixCommentRoute, mixPatchRoute} {
			if recorded[mount].NotReplayed == "" {
				t.Errorf("the record of %s omits its safety exclusions", mount)
			}
		}
	}

	const earlier = -240 * time.Hour
	if _, err := c.database.Pool.Exec(t.Context(), `update artifact_versions v set created_at = v.created_at - interval '240 hours' from artifacts a where a.id = v.artifact_id and a.kind = 'file'`); err != nil {
		t.Fatal(err)
	}
	seeded := contentRecord()
	seeded.Source.Kind = copySourceSeed
	seeded.WriteTargets.From, seeded.WriteTargets.To = c.source.From.Add(earlier), c.source.To.Add(earlier)
	setup := planAsTheRunDoes(t, c.database, mixDocument{Schema: mixSchema, Routes: routes}, seeded)
	empty := newMixRun(setup, newLogger("test", io.Discard)).record(nil, nil, nil, mixSocketCounts{}).WriteContent
	for _, route := range routes {
		mount := route.Method + " " + route.Route
		if got := planMix(setup, time.Second, 1).WriteContent[mount]; got.Fallback == "" {
			t.Errorf("the plan of %s omits the seed's content fallback", mount)
		}
	}
	for _, route := range routes {
		mount := route.Method + " " + route.Route
		if got := empty[mount]; got.Fallback == "" {
			t.Errorf("the record of %s on a seed that holds a file alone is %+v, want why it falls back", mount, got)
		}
	}
}
