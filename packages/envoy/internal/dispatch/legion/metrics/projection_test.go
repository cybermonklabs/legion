package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/measures"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type projectionMetricFixture struct {
	Initial struct {
		At    time.Time       `json:"at"`
		State json.RawMessage `json:"state"`
	} `json:"initial"`
	Commits []struct {
		Name     string               `json:"name"`
		At       time.Time            `json:"at"`
		Messages []contracts.Envelope `json:"messages"`
		State    json.RawMessage      `json:"state"`
	} `json:"commits"`
	Final   json.RawMessage       `json:"final"`
	History []projectionMetricRow `json:"history"`
}

type projectionMetricRow struct {
	Commit int             `json:"commit"`
	Issue  string          `json:"issue"`
	Field  string          `json:"field"`
	Value  json.RawMessage `json:"value"`
	At     time.Time       `json:"at"`
}

func projectionMetricField(field string) string {
	switch field {
	case "stepRole":
		return legion.FieldStepRole
	case "waitingOn":
		return legion.FieldWaitingOn
	default:
		return field
	}
}

func projectionMetricValue(t testing.TB, row projectionMetricRow) string {
	t.Helper()
	var value any
	if row.Field == legion.FieldAdmission {
		type recordedAdmission legion.Admission
		var admission recordedAdmission
		if err := json.Unmarshal(row.Value, &admission); err != nil {
			t.Fatal(err)
		}
		value = admission
	} else if err := json.Unmarshal(row.Value, &value); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func seedProjectionMetricHistory(t *testing.T, database *store.Store, rows []projectionMetricRow) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, row := range rows {
		if _, err := tx.Exec(t.Context(), `insert into legion_observations (project, issue_key, field, value, observed_at, changed_at)
			values ('LEGION', $1, $2, $3::jsonb, $4, $4)`, row.Issue, projectionMetricField(row.Field), projectionMetricValue(t, row), row.At); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func seedProjectionMetricEvents(t *testing.T, database *store.Store, fixture projectionMetricFixture) {
	t.Helper()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	closed := fixture.Commits[len(fixture.Commits)-1].At
	filed := fixture.Commits[4].At.Add(30 * time.Minute)
	exec(`insert into projects (key, name, default_assignee) values ('LEGION', 'LEGION', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at, closed_at)
		values ('LEGION-1', 'LEGION', 1, 'Projection history', 'done', 'A', '{"kind":"user","id":"alice"}', $1, $2)`, fixture.Initial.At.Add(-time.Hour), closed)
	exec(`insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
		values ('LEGION-2', 'LEGION', 2, 'A filed child', 'triage', 'B', 'LEGION-1', $1::jsonb, $2)`, legiontest.SessionActor("implementer", "LEGION-1"), filed)
	event := func(issue string, seq int, kind, actor, payload string, at time.Time) {
		t.Helper()
		exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, $3, $4::jsonb, $5::jsonb, false, $6)`, issue, seq, kind, actor, payload, at)
	}
	event("LEGION-1", 1, "issue.created", `{"kind":"user","id":"alice"}`, `{"key":"LEGION-1","title":"Projection history","status":"in_progress"}`, fixture.Initial.At.Add(-time.Hour))
	event("LEGION-1", 2, "comment.created", legiontest.SessionActor("architect", "LEGION-1"), `{}`, fixture.Initial.At)
	event("LEGION-1", 3, "comment.created", legiontest.SessionActor("implementer", "LEGION-1"), `{}`, fixture.Commits[4].At)
	event("LEGION-1", 4, "issue.closed", legiontest.SessionActor("merger", "LEGION-1"), `{"status":"done"}`, closed)
	event("LEGION-2", 1, "issue.created", legiontest.SessionActor("implementer", "LEGION-1"), `{"key":"LEGION-2","title":"A filed child","status":"triage","parent":"LEGION-1","ancestors":["LEGION-1"]}`, filed)
	exec(`update issues set last_seq = case key when 'LEGION-1' then 4 else 1 end where project_key = 'LEGION'`)
}

type projectionMetricResults struct {
	Facts   map[string]ClosedFacts
	Filings []IssueFiling
	Days    map[string][]measures.DayPart
	Folds   map[Scope][]any
}

func projectionMetricResultsOf(population *Population) projectionMetricResults {
	result := projectionMetricResults{Facts: ProjectFactsClosed(population, nil), Filings: ProjectFilings(population), Days: map[string][]measures.DayPart{}, Folds: map[Scope][]any{}}
	finished := map[time.Time][]IssueFacts{}
	filed := map[time.Time][]IssueFiling{}
	for _, key := range population.Keys {
		row, exists := result.Facts[key]
		if !exists || row.ClosedAt == nil {
			continue
		}
		day := measures.Midnight(*row.ClosedAt)
		finished[day] = append(finished[day], row.Grown(row.Growth, population.To.Sub(row.AsOf)))
	}
	for _, row := range result.Filings {
		day := measures.Midnight(row.At)
		filed[day] = append(filed[day], row)
	}
	var days []time.Time
	for day := range finished {
		days = append(days, day)
	}
	for day := range filed {
		if _, exists := finished[day]; !exists {
			days = append(days, day)
		}
	}
	slices.SortFunc(days, func(a, b time.Time) int { return a.Compare(b) })
	for _, day := range days {
		rows := finished[day]
		if len(rows) > 0 {
			result.Days["work"] = append(result.Days["work"], WorkTimeDay(day, rows)...)
			result.Days["phase"] = append(result.Days["phase"], PhaseTimeDay(day, rows)...)
			result.Days["rework"] = append(result.Days["rework"], ReworkDay(day, rows)...)
		}
		result.Days["splitting"] = append(result.Days["splitting"], SplittingDay(day, rows, filed[day])...)
	}
	for _, scope := range []Scope{ScopeAll, ScopeRoots, ScopeChildren} {
		result.Folds[scope] = []any{FoldWorkTime(result.Days["work"], scope), FoldPhaseTime(result.Days["phase"], scope),
			FoldRework(result.Days["rework"], scope), FoldSplitting(result.Days["splitting"], scope)}
	}
	return result
}

func TestProjectionHistoryProducesTheCommittedMetrics(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "..", "..", "..", "contracts", "fixtures", "daemon-api", "state-projection.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture projectionMetricFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Commits) < 5 || len(fixture.History) == 0 {
		t.Fatal("the producer fixture has no committed metric trace")
	}
	actual, oracle := storetest.Open(t), storetest.Open(t)
	seedProjectionMetricEvents(t, actual, fixture)
	seedProjectionMetricEvents(t, oracle, fixture)
	initial := slices.DeleteFunc(slices.Clone(fixture.History), func(row projectionMetricRow) bool { return row.Commit != 0 })
	seedProjectionMetricHistory(t, actual, initial)
	seedProjectionMetricHistory(t, oracle, fixture.History)
	var reads atomic.Int32
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		http.Error(w, "the established producer snapshot requires no HTTP read", http.StatusServiceUnavailable)
	}))
	t.Cleanup(daemon.Close)
	if _, err := legion.PutSettings(t.Context(), actual.Pool, "LEGION", daemon.URL, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	var snapshot legion.State
	if err := json.Unmarshal(fixture.Initial.State, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Daemon == nil || snapshot.Daemon.StateSeq == nil {
		t.Fatal("the initial producer snapshot has no watermark")
	}
	if _, err := actual.Pool.Exec(t.Context(), `insert into legion_event_cursors (project, state_url, run, last_seq, state_id, schema_version, last_read_started_at)
		values ('LEGION', $1, $2, $3, $4, $5, $6) on conflict (project) do update
		set state_url=excluded.state_url, run=excluded.run, last_seq=excluded.last_seq, state_id=excluded.state_id,
			schema_version=excluded.schema_version, last_read_started_at=excluded.last_read_started_at, read_reasons='{}'`,
		daemon.URL, snapshot.Daemon.StateRun, *snapshot.Daemon.StateSeq, snapshot.Daemon.StateID, snapshot.Daemon.SchemaVersion, fixture.Initial.At); err != nil {
		t.Fatal(err)
	}
	_, url := testnats.Start(t)
	urls := []string{url}
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{})
	publisher, err := envoybustest.Connect(urls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	callers, err := actual.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := legion.ReserveLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := legion.StartIntake(ctx, func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect(urls, envoybustest.WithName(name))
	}, actual.Pool, leases, nil, legion.StateReaders{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })
	testwait.Eventually(t, "projection metric intake binds its durable", func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, envoybustest.DispatchLegionStateDurable)
		return err == nil && info.PushBound
	})
	for _, commit := range fixture.Commits {
		for _, envelope := range commit.Messages {
			ack, err := publisher.PublishAckWithin(t.Context(), envelope)
			if err != nil {
				t.Fatal(err)
			}
			if ack.Sequence == 0 {
				t.Fatal("producer message bypassed JetStream")
			}
			testwait.Eventually(t, "projection metric intake acknowledges the producer commit", func() bool {
				info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, envoybustest.DispatchLegionStateDurable)
				return err == nil && info.AckFloor.Stream >= ack.Sequence && info.NumAckPending == 0 && info.NumPending == 0
			})
		}
	}
	cancel()
	stop()
	if count := reads.Load(); count != 0 {
		t.Fatalf("metrics intake made %d HTTP reads after its established initial snapshot, want none", count)
	}
	finalAt := fixture.Commits[len(fixture.Commits)-1].At.Add(time.Hour)
	read := func(database *store.Store) (*Population, projectionMetricResults) {
		t.Helper()
		population, err := ReadProject(t.Context(), database.Pool, "LEGION", finalAt)
		if err != nil {
			t.Fatal(err)
		}
		return population, projectionMetricResultsOf(population)
	}
	population, got := read(actual)
	wantPopulation, want := read(oracle)
	if len(got.Facts) == 0 || len(got.Filings) == 0 || len(got.Days) != 4 {
		t.Fatalf("empty metric proof: facts=%d filings=%d day families=%d", len(got.Facts), len(got.Filings), len(got.Days))
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("producer committed-history metrics differ\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
	for _, key := range population.Keys {
		if !reflect.DeepEqual(population.Issues[key].Observed, wantPopulation.Issues[key].Observed) {
			t.Fatalf("%s metric inputs differ from committed producer history", key)
		}
	}
	collapsed := *population
	collapsed.Issues = make(map[string]*Issue, len(population.Issues))
	for key, issue := range population.Issues {
		copy := *issue
		copy.Observed = make(map[string][]Mark, len(issue.Observed))
		for field, marks := range issue.Observed {
			if len(marks) > 0 {
				copy.Observed[field] = slices.Clone(marks[len(marks)-1:])
			}
		}
		collapsed.Issues[key] = &copy
	}
	mutated := projectionMetricResultsOf(&collapsed)
	if reflect.DeepEqual(mutated.Facts, want.Facts) || reflect.DeepEqual(mutated.Days, want.Days) {
		t.Fatal("whole-trace last-value collapse did not change both the full facts and metric day parts")
	}
	t.Logf("%d producer commits: complete facts, filings, four metric day families and all cuts equal the independent committed oracle; HTTP reads=0", len(fixture.Commits))
}
