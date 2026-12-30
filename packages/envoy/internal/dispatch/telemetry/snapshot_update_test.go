package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// heldRows is the store's answer to heldVisibilitiesStatement where its newest snapshot row of each
// project is as projects states it.
func heldRows(t *testing.T, projects ...Visibility) string {
	t.Helper()
	var rows strings.Builder
	encoder := json.NewEncoder(&rows)
	for _, project := range projects {
		if err := encoder.Encode(heldVisibility{Project: project.Project, Visibility: project.Visibility, EventID: project.EventID, Repositories: project.Repositories, HasSnapshot: 1}); err != nil {
			t.Fatal(err)
		}
	}
	return rows.String()
}

// storeReads is statements with the text of each read that Update sends the store before it reads
// Dispatch's database replaced by the read's name.
func storeReads(statements []string) []string {
	names := slices.Clone(statements)
	for i, statement := range names {
		switch {
		case statement == heldVisibilitiesStatement:
			names[i] = "held"
		case strings.HasPrefix(statement, "SELECT DISTINCT"):
			names[i] = "capture"
		}
	}
	return names
}

func TestASnapshotStoresEachProjectTheStoreHoldsOtherwise(t *testing.T) {
	t.Parallel()
	const insert = "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) FORMAT JSONEachRow\n"
	held := strings.Join([]string{
		`{"project":"PB","held_visibility":"public","newest_event_id":7,"held_repositories":["acme/pub"],"has_snapshot":1}`,
		`{"project":"PV","held_visibility":"private","newest_event_id":9,"held_repositories":[],"has_snapshot":1}`,
		`{"project":"PT","held_visibility":"private","newest_event_id":11,"held_repositories":["acme/tied"],"repositories_disagree":1,"has_snapshot":1}`,
		`{"project":"PS","held_visibility":"public","newest_event_id":11,"held_repositories":[],"has_snapshot":0}`,
	}, "\n") + "\n"
	heldAfterStreamSnapshot := strings.Replace(held,
		`"project":"PS","held_visibility":"public","newest_event_id":11,"held_repositories":[],"has_snapshot":0`,
		`"project":"PS","held_visibility":"public","newest_event_id":11,"held_repositories":[],"has_snapshot":1`, 1)
	asHeld := []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 9},
	}
	changedTo := func(project Visibility) []Visibility {
		current := slices.DeleteFunc(slices.Clone(asHeld), func(each Visibility) bool { return each.Project == project.Project })
		return append(current, project)
	}
	for _, row := range []struct {
		name     string
		current  []Visibility
		refusals int
		want     []string
		thenHeld string
	}{
		{"what the store holds, read with a lower event id", asHeld, 0, nil, ""},
		{"disagreeing newest rows whose selected list already matches", changedTo(Visibility{Project: "PT", Visibility: "private", EventID: 11, Repositories: []string{"acme/tied"}}), 0,
			[]string{`{"project_key":"PT","visibility":"private","event_id":11,"is_snapshot":1,"repositories":["acme/tied"]}`}, ""},
		{"a repository the store does not hold", changedTo(Visibility{Project: "PV", Visibility: "private", EventID: 9, Repositories: []string{"acme/new"}}), 0,
			[]string{`{"project_key":"PV","visibility":"private","event_id":9,"is_snapshot":1,"repositories":["acme/new"]}`}, ""},
		{"a project made private with no event", changedTo(Visibility{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}}), 0,
			[]string{`{"project_key":"PB","visibility":"private","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`}, ""},
		{"a newer visibility event the store does not hold", changedTo(Visibility{Project: "PV", Visibility: "private", EventID: 21}), 0,
			[]string{`{"project_key":"PV","visibility":"private","event_id":21,"is_snapshot":1,"repositories":[]}`}, ""},
		{"a project the store does not hold", changedTo(Visibility{Project: "PN", Visibility: "private", EventID: 15}), 0,
			[]string{`{"project_key":"PN","visibility":"private","event_id":15,"is_snapshot":1,"repositories":[]}`}, ""},
		{"a project held by a stream row alone", append(slices.Clone(asHeld), Visibility{Project: "PS", Visibility: "public", EventID: 11}), 0,
			[]string{`{"project_key":"PS","visibility":"public","event_id":11,"is_snapshot":1,"repositories":[]}`}, heldAfterStreamSnapshot},
		{"a project held by a stream row alone, read with a lower event id", append(slices.Clone(asHeld), Visibility{Project: "PS", Visibility: "public", EventID: 4}), 0,
			[]string{`{"project_key":"PS","visibility":"public","event_id":11,"is_snapshot":1,"repositories":[]}`}, heldAfterStreamSnapshot},
		{"a change ClickHouse refuses once", changedTo(Visibility{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}}), 1,
			[]string{`{"project_key":"PB","visibility":"private","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeClickHouse{projects: held, failAt: insert, failures: row.refusals}
			stored := &Snapshot{client: startFake(t, fake), proofBudget: slowStoreProofBudget}
			beforeRead := []string{"held"}
			read := func(context.Context) ([]Visibility, error) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				if !slices.Equal(storeReads(fake.statements), beforeRead) {
					t.Errorf("Update read Dispatch's database after the statements %q, want after the store's reads %q alone", fake.statements, beforeRead)
				}
				return row.current, nil
			}
			for range row.refusals {
				if n, err := stored.Update(t.Context(), read); n != 0 || !IsCode(err, 999) {
					t.Fatalf("Update of a change ClickHouse refuses = %d, %v; want 0 and refusal code 999", n, err)
				}
				fake.mu.Lock()
				fake.statements = nil
				fake.mu.Unlock()
			}
			n, err := stored.Update(t.Context(), read)
			if err != nil || n != len(row.want) {
				t.Errorf("Update = %d, %v; want %d", n, err, len(row.want))
			}
			var rows []string
			for _, statement := range fake.statements[1:] {
				rows = append(rows, strings.Split(strings.TrimSuffix(strings.TrimPrefix(statement, insert), "\n"), "\n")...)
			}
			if !slices.Equal(rows, row.want) {
				t.Errorf("Update stored %q, want %q", rows, row.want)
			}
			if row.thenHeld != "" {
				fake.mu.Lock()
				fake.projects = row.thenHeld
				fake.statements = nil
				fake.mu.Unlock()
				beforeRead = []string{"held", "capture"}
				if n, err := stored.Update(t.Context(), read); err != nil || n != 0 {
					t.Errorf("second pass after snapshot = %d, %v; want 0", n, err)
				}
				fake.mu.Lock()
				sent := slices.Clone(fake.statements)
				fake.mu.Unlock()
				if !slices.Equal(storeReads(sent), beforeRead) {
					t.Errorf("second pass after snapshot sent %q, want the store's reads %q alone", sent, beforeRead)
				}
			}
		})
	}
}

func TestASnapshotStoresEachProjectWhoseVisibilityOrRepositoriesChanged(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	boot := []Visibility{
		{Project: "PB", Visibility: "public", EventID: 7, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 9, Repositories: []string{}},
	}
	stored := Run(t.Context(), Config{URL: server.URL, Schema: Login{User: "legion_schema"}}, fake.lock,
		func(context.Context) ([]Visibility, error) { return boot, nil }, clock.Real(), time.Millisecond)
	if stored == nil {
		t.Fatal("Run returned no snapshot, though its first run stored one")
	}
	inserts := func() []string {
		t.Helper()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		var rows []string
		for _, statement := range fake.statements {
			if body, ok := strings.CutPrefix(statement, "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) FORMAT JSONEachRow\n"); ok {
				rows = append(rows, body)
			}
		}
		fake.statements = nil
		return rows
	}
	holds := map[string]Visibility{}
	hold := func(insert string) {
		t.Helper()
		for line := range strings.Lines(insert) {
			var row snapshotRow
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("read an inserted snapshot row %q: %v", line, err)
			}
			holds[row.ProjectKey] = Visibility{Project: row.ProjectKey, Visibility: row.Visibility, EventID: row.EventID, Repositories: row.Repositories}
		}
		answer := heldRows(t, slices.Collect(maps.Values(holds))...)
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.projects = answer
	}
	booted := inserts()
	if len(booted) != 1 {
		t.Fatalf("Run inserted the boot snapshot %d times, want once: %q", len(booted), booted)
	}
	hold(booted[0])
	update := func(step string, current []Visibility, want ...string) {
		t.Helper()
		n, err := stored.Update(t.Context(), func(context.Context) ([]Visibility, error) { return current, nil })
		if err != nil {
			t.Fatalf("%s: Update: %v", step, err)
		}
		var rows []string
		for _, insert := range inserts() {
			hold(insert)
			rows = append(rows, strings.Split(strings.TrimSuffix(insert, "\n"), "\n")...)
		}
		if n != len(want) || strings.Join(rows, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: Update stored %d rows %q, want %q", step, n, rows, want)
		}
	}
	update("a read of what the boot stored, with lower event ids", []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 0},
	})
	update("a private project that names a repository after boot", []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 0, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PV","visibility":"private","event_id":9,"is_snapshot":1,"repositories":["acme/pub"]}`)
	update("a project made private with no event, and a project created after boot", []Visibility{
		{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PN", Visibility: "private", EventID: 15, Repositories: []string{"acme/new"}},
		{Project: "PV", Visibility: "private", EventID: 0, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PB","visibility":"private","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`,
		`{"project_key":"PN","visibility":"private","event_id":15,"is_snapshot":1,"repositories":["acme/new"]}`)
	update("a newer visibility event that leaves the visibility as stored", []Visibility{
		{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PN", Visibility: "private", EventID: 15, Repositories: []string{"acme/new"}},
		{Project: "PV", Visibility: "private", EventID: 21, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PV","visibility":"private","event_id":21,"is_snapshot":1,"repositories":["acme/pub"]}`)

	fake.mu.Lock()
	fake.failAt, fake.failures = "INSERT INTO events.project_visibility (", 1
	fake.mu.Unlock()
	refused := []Visibility{{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}}}
	if _, err := stored.Update(t.Context(), func(context.Context) ([]Visibility, error) { return refused, nil }); err == nil {
		t.Fatal("Update of a change ClickHouse refuses answered no error")
	}
	inserts()
	update("the change ClickHouse refused, read again", refused,
		`{"project_key":"PB","visibility":"public","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`)
	heldAA := heldRows(t, Visibility{Project: "AA", Visibility: "public", EventID: 2})
	t.Run("capture timeout preserves visibility closure", func(t *testing.T) {
		t.Parallel()
		captureEnded := make(chan struct{})
		releaseCapture := make(chan struct{})
		calls := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if string(body) == heldVisibilitiesStatement {
				_, _ = io.WriteString(w, heldAA)
				return
			}
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				calls <- "capture"
				select {
				case <-r.Context().Done():
				case <-releaseCapture:
				}
				close(captureEnded)
				return
			}
			calls <- "visibility"
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(releaseCapture) })
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{{Project: "AA", Visibility: "public", EventID: 2}})
		snapshot.proofBudget = recordProofBudget
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		changed, err := snapshot.Update(ctx, func(ctx context.Context) ([]Visibility, error) {
			select {
			case <-captureEnded:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			calls <- "source"
			if ctx.Err() != nil {
				t.Errorf("capture consumed the source read's deadline: %v", ctx.Err())
			}
			return []Visibility{{Project: "AA", Visibility: "private", EventID: 2}}, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || changed != 1 {
			t.Fatalf("capture timeout: changed=%d error=%v", changed, err)
		}
		close(calls)
		var got []string
		for call := range calls {
			got = append(got, call)
		}
		if strings.Join(got, ",") != "capture,source,visibility" {
			t.Fatalf("capture timeout ordering: %v", got)
		}
	})
	t.Run("proof failure follows visibility closure", func(t *testing.T) {
		t.Parallel()
		held := heldRows(t, Visibility{Project: "AA", Visibility: "public", EventID: 2}, Visibility{Project: "BB", Visibility: "public", EventID: 2})
		calls := make(chan string, 5)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			switch {
			case string(body) == heldVisibilitiesStatement:
				_, _ = io.WriteString(w, held)
			case strings.HasPrefix(string(body), "SELECT DISTINCT"):
				calls <- "capture"
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "BB", ProjectKey: "BB", Issue: "BB-1", EventID: 4, Type: "step.recorded", Subject: "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded"})
			case strings.HasPrefix(string(body), "INSERT INTO events.project_visibility"):
				calls <- "visibility"
			case strings.HasPrefix(string(body), "INSERT INTO events.timeline_changes"):
				calls <- "mark"
				if strings.Contains(string(body), `"project":"BB"`) {
					t.Error("the source-private captured row marked its timeline")
				}
			default:
				calls <- "proof"
				if strings.Contains(string(body), `"project":"BB"`) {
					t.Error("proof insert authorized the source-private captured row")
				}
				http.Error(w, "proof refused", http.StatusForbidden)
			}
		}))
		t.Cleanup(server.Close)
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{
			{Project: "AA", Visibility: "public", EventID: 2}, {Project: "BB", Visibility: "public", EventID: 2},
		})
		changed, err := snapshot.Update(t.Context(), func(context.Context) ([]Visibility, error) {
			calls <- "source"
			return []Visibility{{Project: "AA", Visibility: "public", EventID: 2}, {Project: "BB", Visibility: "private", EventID: 2}}, nil
		})
		close(calls)
		var gotCalls []string
		for call := range calls {
			gotCalls = append(gotCalls, call)
		}
		if err == nil || changed != 1 || strings.Join(gotCalls, ",") != "capture,source,visibility,mark,proof" {
			t.Fatalf("failed proof closure ordering: changed=%d error=%v calls=%v", changed, err, gotCalls)
		}
		if snapshot.rows["BB"].Visibility != "private" {
			t.Error("failed proof insert discarded the completed private visibility observation")
		}
	})
	t.Run("failed source evidence certifies nothing", func(t *testing.T) {
		t.Parallel()
		calls := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if string(body) == heldVisibilitiesStatement {
				_, _ = io.WriteString(w, heldAA)
				return
			}
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				calls <- "capture"
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				return
			}
			calls <- "write"
		}))
		t.Cleanup(server.Close)
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{{Project: "AA", Visibility: "public", EventID: 2}})
		sourceErr := errors.New("source read refused")
		if _, err := snapshot.Update(t.Context(), func(context.Context) ([]Visibility, error) { return nil, sourceErr }); !errors.Is(err, sourceErr) {
			t.Fatalf("failed source read: %v", err)
		}
		close(calls)
		var got []string
		for call := range calls {
			got = append(got, call)
		}
		if strings.Join(got, ",") != "capture" {
			t.Fatalf("failed source observation wrote visibility or proof: %v", got)
		}
	})
	t.Run("visibility failure certifies nothing", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var writes []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if string(body) == heldVisibilitiesStatement {
				_, _ = io.WriteString(w, heldAA)
				return
			}
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				return
			}
			mu.Lock()
			writes = append(writes, string(body))
			mu.Unlock()
			http.Error(w, "visibility refused", http.StatusForbidden)
		}))
		t.Cleanup(server.Close)
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{{Project: "AA", Visibility: "public", EventID: 2}})
		if _, err := snapshot.Update(t.Context(), func(context.Context) ([]Visibility, error) {
			return []Visibility{{Project: "AA", Visibility: "public", EventID: 2, Repositories: []string{"example/new"}}}, nil
		}); err == nil {
			t.Fatal("refused visibility insert returned no error")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(writes) != 1 || !strings.HasPrefix(writes[0], "INSERT INTO events.project_visibility") {
			t.Fatalf("refused visibility write was followed by a proof: %q", writes)
		}
	})
	t.Run("unchanged passes capture and failed capture is not reused", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		captures, marks, proofs := 0, 0, 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if string(body) == heldVisibilitiesStatement {
				_, _ = io.WriteString(w, heldAA)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				captures++
				if captures == 1 {
					_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				} else {
					http.Error(w, "capture refused", http.StatusForbidden)
				}
				return
			}
			if strings.HasPrefix(string(body), "INSERT INTO events.timeline_changes") {
				marks++
				return
			}
			if strings.HasPrefix(string(body), "INSERT INTO events.dispatch_record_publications") {
				proofs++
				return
			}
			t.Errorf("unchanged visibility issued an unexpected write: %s", body)
		}))
		t.Cleanup(server.Close)
		current := []Visibility{{Project: "AA", Visibility: "public", EventID: 2}}
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), current)
		read := func(context.Context) ([]Visibility, error) { return current, nil }
		if changed, err := snapshot.Update(t.Context(), read); err != nil || changed != 0 {
			t.Fatalf("unchanged proof refresh: changed=%d error=%v", changed, err)
		}
		if changed, err := snapshot.Update(t.Context(), read); err == nil || changed != 0 {
			t.Fatalf("failed unchanged capture: changed=%d error=%v", changed, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if captures != 2 || marks != 1 || proofs != 1 {
			t.Fatalf("capture retry reused a prior list: captures=%d marks=%d proofs=%d", captures, marks, proofs)
		}
	})
}
