package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRosterSessionsReadNewestDistinctActorsFromTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, database.Pool.Config().ConnConfig.ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `create temporary table events (actor jsonb, created_at timestamptz);
		create index on events ((actor->>'id'), created_at desc) where actor->>'kind' = 'session';
		insert into events values
		('{"kind":"session","id":"older"}', '2026-11-01'),
		('{"kind":"session","id":"newest"}', '2026-11-03'),
		('{"kind":"session","id":"newest"}', '2026-11-02'),
		('{"kind":"session","id":"ses-lg-0000"}', '2026-11-04'),
		('{"kind":"person","id":"not-session"}', '2026-11-05')`); err != nil {
		t.Fatal(err)
	}
	ids, err := copySessionActors(ctx, conn, []string{"ses-lg-0000"}, 4)
	if err != nil || !slices.Equal(ids, []string{"newest", "older"}) {
		t.Fatalf("copy actors: %v: %v", ids, err)
	}
}

func TestDispatchListsTheRosterFrontsRealAndAddedSessions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"session_id":"ses-lg-0000","state":"live","machine_id":"registered","host":"registered","dir":"/work/ses-lg-0000","title":"load ses-lg-0000","roles":[],"capabilities":[],"last_seen":1800000000000}]`)
	}))
	defer listener.Close()
	up, _ := url.Parse(listener.URL)
	front := httptest.NewServer(newRosterFront(up, []string{"copy-session", "ses-lg-0001"}, rosterFrontAll, newLogger("test", io.Discard)))
	defer front.Close()
	handler, _ := newCopyTestServerWith(t, database, func(input *dispatchapi.DepsInput) { input.EnvoyURL = front.URL })
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
	req.Header.Set("X-Dispatch-User", "alice")
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, req)
	var agents []dispatchenvoy.Session
	if err := json.Unmarshal(answer.Body.Bytes(), &agents); err != nil || answer.Code != 200 || len(agents) != 3 {
		t.Fatalf("Dispatch GET /api/v1/agents: %d %s: %v", answer.Code, answer.Body.Bytes(), err)
	}
	for _, id := range []string{"ses-lg-0000", "copy-session", "ses-lg-0001"} {
		if !slices.ContainsFunc(agents, func(row dispatchenvoy.Session) bool { return row.SessionID == id && row.State == "live" }) {
			t.Errorf("Dispatch did not list %s live: %+v", id, agents)
		}
	}
}

func TestRosterSessionsCommandRecordsASeedShortfallAndRefusesAProductionShortfall(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writeSmallCopySource(t, database, "ROS", 1)
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'ROS-1', max(seq) + 1, 'issue.updated', '{"kind":"session","id":"copy-only"}', '{}'::jsonb, false, now()
		from events where issue_key = 'ROS-1'`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pgPath, mixPath, copyPath, rosterPath := filepath.Join(dir, "pg-url"), filepath.Join(dir, "mix.json"), filepath.Join(dir, "copy.json"), filepath.Join(dir, "roster.json")
	if err := os.WriteFile(pgPath, []byte(database.Pool.Config().ConnConfig.ConnString()), 0o600); err != nil {
		t.Fatal(err)
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: mixSource{Complete: true},
		Sessions: mixSessions{Day: mixSessionStat{Peak: 1}}}
	if err := writeIndentedJSON(mixPath, doc); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{copySourceSeed, copySourceDump} {
		rec := copyRecord{Schema: copySchema, Multiple: 1, Source: copySource{Kind: source}, ProjectSpans: []copyProjectSpan{{Project: "ROS", Issues: 1}}}
		if err := writeIndentedJSON(copyPath, rec); err != nil {
			t.Fatal(err)
		}
		var stdout bytes.Buffer
		err := rosterSessionsCommand(t.Context(), []string{"-pg-file", pgPath, "-mix", mixPath, "-copy", copyPath,
			"-mix-hour", "day", "-session-multiple", "5", "-registered-session-multiple", "1", "-out", rosterPath}, &stdout)
		if source == copySourceSeed && err != nil {
			t.Fatalf("seed command: %v", err)
		}
		if source == copySourceDump && (err == nil || !strings.Contains(err.Error(), "3 would have no event")) {
			t.Fatalf("production shortfall: %v", err)
		}
		population, readErr := readRosterSessions(rosterPath)
		if readErr != nil || population.FromCopy != 1 || population.MadeUp != 3 || population.AddedWithoutEvents != 3 || population.IDs[0] != "copy-only" {
			t.Fatalf("recorded shortfall: %+v: %v", population, readErr)
		}
	}
}

func TestTheRosterOfALoadByAgentsRegistersAndAddsTheSessionsItsFileNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writeSmallCopySource(t, database, "ROS", 1)
	dir := t.TempDir()
	pgPath, mixPath, copyPath, rosterPath := filepath.Join(dir, "pg-url"), filepath.Join(dir, "mix.json"), filepath.Join(dir, "copy.json"), filepath.Join(dir, "roster.json")
	if err := os.WriteFile(pgPath, []byte(database.Pool.Config().ConnConfig.ConnString()), 0o600); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	doc := mixDocument{Schema: mixAgentsSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: day, To: day.Add(24 * time.Hour), Complete: true},
		Agents: &mixAgents{Hour: day.Add(9 * time.Hour), Multiple: 2.5, Connected: 4, Target: 10, Registered: 3, ScheduleSHA256: "the judged hour's",
			Page: mixAgentsPage{Rules: "4"}, Closes: &mixCloses{Source: mixClosesGiven}},
		Sessions: mixSessions{Day: mixSessionStat{Peak: 4}}}
	rec := copyRecord{Schema: copySchema, Multiple: 1, Source: copySource{Kind: copySourceSeed}, ProjectSpans: []copyProjectSpan{{Project: "ROS", Issues: 1}}}
	for path, v := range map[string]any{mixPath: doc, copyPath: rec} {
		if err := writeIndentedJSON(path, v); err != nil {
			t.Fatal(err)
		}
	}
	command := func(flags ...string) error {
		return rosterSessionsCommand(t.Context(), append([]string{"-pg-file", pgPath, "-mix", mixPath, "-copy", copyPath, "-session-multiple", "2.5", "-out", rosterPath}, flags...), io.Discard)
	}
	if err := command("-registered-session-multiple", "1"); err == nil || !strings.Contains(err.Error(), "registers 3 sessions") {
		t.Fatalf("a registered multiple beside a load by agents: %v", err)
	}
	if err := command(); err != nil {
		t.Fatal(err)
	}
	roster, err := readRosterSessions(rosterPath)
	if err != nil || roster.Registered != 3 || roster.Added != 7 {
		t.Fatalf("registered %d and added %d, want the file's 3 registered and the other 7 of its 10 agents: %v", roster.Registered, roster.Added, err)
	}
}
