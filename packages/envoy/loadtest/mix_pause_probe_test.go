package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func never(int) bool { return false }

func afterNine(version int) bool { return version == 9 }

func threeTimes(i int) bool { return i%10 == 9 && i < 39 }

func TestProbeLateSettle2s(t *testing.T) { probeUploads(t, docs.DefaultSettle, never, afterNine) }

func TestProbeLateSettle1h(t *testing.T) { probeUploads(t, time.Hour, never, afterNine) }

func TestProbeThreeSettle2s(t *testing.T) {
	t.Cleanup(func() { t.Error("ends here on purpose, so that its log is printed") })
	probeUploads(t, docs.DefaultSettle, threeTimes, never)
}

func probeContentCopy(t *testing.T, settle time.Duration) contentCopy {
	t.Helper()
	database := storetest.Open(t)
	handler, stop := newStoppableEditTestServer(t, database, 0, settle)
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

func probeUploads(t *testing.T, settle time.Duration, pauseBefore, pauseAfter func(int) bool) {
	t.Parallel()
	c := probeContentCopy(t, settle)
	route := contentRoute(mixUploadRoute, "key", "ED-2", 3)
	route.Statuses = map[string]float64{"2xx": 5}
	mr, d := c.replayOf(t, contentRecord(), route)
	r := rand.New(rand.NewPCG(3, 9))
	plan := c.documentRows(t, c.value(t, `select id::text from artifacts where issue_key = 'ED-2' and slug = 'plan-md'`))
	version, holds := 2, 2
	files, documents, versions := 0, 0, 0
	for i := range 40 {
		if pauseBefore(i) {
			time.Sleep(3 * time.Second)
			settled, _ := newestVersion(t, c.database.Pool, c.design)
			t.Logf("pause before upload %d: the design holds version %d, was %d", i+1, settled, version)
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
			t.Logf("upload %d wrote version %d of the design", i+1, version)
			if pauseAfter(version) {
				time.Sleep(3 * time.Second)
				settled, _ := newestVersion(t, c.database.Pool, c.design)
				t.Logf("pause after version %d: the design holds version %d", version, settled)
			}
		case c.value(t, `select count(*)::text from artifacts where kind = 'doc'`) != made:
			documents++
			t.Logf("upload %d wrote a new document", i+1)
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
