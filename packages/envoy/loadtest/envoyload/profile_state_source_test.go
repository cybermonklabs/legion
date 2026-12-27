package envoyload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProfileStateSourceCommitsWholeSnapshotsWithTheirEnvelope(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source, err := newProfileStateSource(ctx, "http://dispatch.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	read := func() map[string]any {
		t.Helper()
		response, err := http.Get(source.URL() + "/legion/v1/state?view=observed")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body map[string]any
		if response.StatusCode != http.StatusOK {
			t.Fatalf("state status = %d", response.StatusCode)
		}
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	initial := read()
	daemon := initial["daemon"].(map[string]any)
	if daemon["stateSeq"] != float64(1) || daemon["project"] != "PROFILE1" {
		t.Fatalf("initial committed daemon = %v", daemon)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	bootstrap, err := source.Commit(1, at)
	if err != nil {
		t.Fatal(err)
	}
	second, err := source.Commit(2, at.Add(time.Microsecond))
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Validate(); err != nil {
		t.Fatalf("state envelope is inadmissible: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(second.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if err := validateProfileState(payload); err != nil {
		t.Fatal(err)
	}
	if _, exists := payload["more"]; exists {
		t.Fatal("complete state message carries more")
	}
	current := read()
	currentDaemon := current["daemon"].(map[string]any)
	issue := current["issues"].(map[string]any)["PROFILE1-1"].(map[string]any)
	slot, _ := issue["slot"].(map[string]any)
	if currentDaemon["stateSeq"] != float64(2) || slot["index"] != float64(2) ||
		payload["stateId"] != daemon["stateId"] || payload["run"] != daemon["stateRun"] ||
		currentDaemon["stateId"] != daemon["stateId"] || bootstrap.EventID == second.EventID {
		t.Fatalf("snapshot/envelope diverged: initial=%v current=%v payload=%v", initial, current, payload)
	}
	for _, sequence := range []int64{2, 4, 0} {
		if _, err := source.Commit(sequence, at.Add(2*time.Microsecond)); err == nil {
			t.Errorf("out-of-order commit %d succeeded", sequence)
		}
	}
	if after := read()["daemon"].(map[string]any)["stateSeq"]; after != float64(2) {
		t.Fatalf("refused commit changed whole state to %v", after)
	}
}

func TestProfileStateSourceKeepsAnInflightReadOnItsCommittedSnapshot(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source, err := newProfileStateSource(ctx, "http://dispatch.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := source.Commit(1, at); err != nil {
		t.Fatal(err)
	}
	captured, release := make(chan struct{}), make(chan struct{})
	writer := &profileStateHeldWriter{ResponseRecorder: httptest.NewRecorder(), captured: captured, release: release}
	done := make(chan struct{})
	go func() {
		defer close(done)
		source.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/legion/v1/state?view=observed", nil))
	}()
	select {
	case <-captured:
	case <-t.Context().Done():
		t.Fatal("state read did not capture its response")
	}
	if _, err := source.Commit(2, at.Add(time.Microsecond)); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	var body struct {
		Daemon struct {
			Seq int64 `json:"stateSeq"`
		} `json:"daemon"`
		Issues map[string]struct {
			Slot struct {
				Index int64 `json:"index"`
			} `json:"slot"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(writer.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Daemon.Seq != 1 || body.Issues["PROFILE1-1"].Slot.Index != 1 {
		t.Fatalf("in-flight read mixed committed snapshots: %+v", body)
	}
}

type profileStateHeldWriter struct {
	*httptest.ResponseRecorder
	captured, release chan struct{}
	once              sync.Once
}

func (w *profileStateHeldWriter) Write(body []byte) (int, error) {
	w.once.Do(func() { close(w.captured); <-w.release })
	return w.ResponseRecorder.Write(body)
}

func TestProfileStatePayloadRejectsIncompleteOrForeignChanges(t *testing.T) {
	t.Parallel()
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, change := range []func(map[string]any){
		func(body map[string]any) { body["more"] = false },
		func(body map[string]any) { body["project"] = "PROFILE2" },
		func(body map[string]any) { body["firstSeq"] = float64(1) },
		func(body map[string]any) { body["events"].([]any)[0].(map[string]any)["issue"] = "PROFILE2-1" },
		func(body map[string]any) {
			body["events"].([]any)[0].(map[string]any)["changes"].([]any)[0].(map[string]any)["new"] = float64(3)
		},
		func(body map[string]any) {
			body["events"].([]any)[0].(map[string]any)["changes"].([]any)[0].(map[string]any)["field"] = "generation"
		},
	} {
		raw, err := json.Marshal(profileStateBody("state-id", "run-id", 2, at))
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if err := validateProfileState(body); err != nil {
			t.Fatal(err)
		}
		change(body)
		if err := validateProfileState(body); err == nil {
			t.Fatalf("invalid state payload accepted: %v", body)
		}
	}
}

const legionSchemaAt9c715778 = `
create schema legion_9c715778;
set search_path to legion_9c715778, public;

create table legion_reads (
  id bigserial primary key,
  project text not null references projects(key) on delete cascade,
  read_at timestamptz not null default now(),
  ok boolean not null,
  error text,
  bytes integer not null default 0 check (bytes >= 0),
  check (ok = (error is null))
);

create index legion_reads_project_read_at on legion_reads (project, read_at desc, id desc);

create table legion_observations (
  id bigserial primary key,
  project text not null references projects(key) on delete cascade,
  issue_key text not null,
  field text not null,
  value jsonb not null,
  observed_at timestamptz not null default now()
);

create unique index legion_observations_point on legion_observations (project, issue_key, field, observed_at);

create index legion_observations_project_observed_at on legion_observations (project, observed_at);

create index legion_reads_read_at on legion_reads (read_at);

create table legion_current (
  project text not null references projects(key) on delete cascade,
  issue_key text not null,
  field text not null,
  value jsonb not null,
  observed_at timestamptz not null,
  primary key (project, issue_key, field)
);

create function legion_observations_current() returns trigger language plpgsql as $$
begin
  insert into legion_current (project, issue_key, field, value, observed_at)
  select distinct on (project, issue_key, field) project, issue_key, field, value, observed_at
  from written
  order by project, issue_key, field, observed_at desc
  on conflict (project, issue_key, field) do update
     set value = excluded.value, observed_at = excluded.observed_at
   where excluded.observed_at > legion_current.observed_at;
  return null;
end;
$$;

create trigger legion_observations_current after insert on legion_observations
  referencing new table as written
  for each statement execute function legion_observations_current();

alter table legion_reads
  add column kind text not null default 'read' check (kind in ('read', 'events')),
  add column reason text,
  add column recorded_at timestamptz not null default now();

create index legion_reads_project_recorded_at on legion_reads (project, recorded_at desc, id desc);

create table legion_event_cursors (
  project text primary key references projects(key) on delete cascade,
  state_url text not null,
  run text,
  last_seq bigint,
  read_reasons text[] not null default '{}',
  read_owed boolean generated always as (cardinality(read_reasons) > 0) stored,
  last_read_started_at timestamptz,
  read_holder bigint,
  read_holds integer not null default 0,
  state_id text,
  schema_version bigint,
  previous_state_id text,
  previous_state_url text,
  foreign_state_ids text[] not null default '{}',
  released_holders bigint[] not null default '{}',
  skipped_state_ids text[] not null default '{}',
  skipped_seqs bigint[] not null default '{}',
  check (cardinality(skipped_state_ids) = cardinality(skipped_seqs))
);
`

type profileAdmissionRows struct {
	kind               string
	lastSeq, slot      int64
	readReasons        []string
	observedAt, readAt time.Time
}

func TestProfileStateAdmissionReadsOneWitnessOnTheBaselineAndHeadSchemas(t *testing.T) {
	for _, schema := range []struct{ name, ddl string }{
		{name: "9c715778", ddl: legionSchemaAt9c715778},
		{name: "head"},
	} {
		t.Run(schema.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			connection, err := storetest.Open(t).Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Release()
			exec := func(statement string, arguments ...any) {
				t.Helper()
				if _, err := connection.Exec(ctx, statement, arguments...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')`, profileStateProject)
			if schema.ddl != "" {
				exec(schema.ddl)
			}
			source, err := newProfileStateSource(ctx, "http://dispatch.example.invalid")
			if err != nil {
				t.Fatal(err)
			}
			record := func(rows profileAdmissionRows) {
				t.Helper()
				for _, table := range []string{"legion_event_cursors", "legion_reads", "legion_observations", "legion_current"} {
					exec(`delete from ` + table)
				}
				exec(`insert into legion_event_cursors (project, state_url, state_id, run, last_seq, read_reasons)
					values ($1, $2, $3, $4, $5, coalesce($6::text[], '{}'))`,
					profileStateProject, source.URL(), source.stateID, source.run, rows.lastSeq, rows.readReasons)
				exec(`insert into legion_reads (project, kind, read_at, ok) values ($1, $2, $3, true)`,
					profileStateProject, rows.kind, rows.readAt)
				exec(`insert into legion_observations (project, issue_key, field, value, observed_at)
					values ($1, $2, 'slot', to_jsonb($3::bigint), $4)`,
					profileStateProject, profileStateIssue, rows.slot, rows.observedAt)
			}
			first := time.Now().UTC().Truncate(time.Microsecond)
			second := first.Add(time.Millisecond)
			admission := func(seq int64, at time.Time, baseline int64) map[string]any {
				t.Helper()
				evidence, err := source.readAdmission(ctx, connection.Conn(), seq, at, first.Add(-time.Minute), baseline)
				if err != nil {
					t.Fatal(err)
				}
				return evidence
			}

			record(profileAdmissionRows{kind: "read", lastSeq: 1, slot: 1, observedAt: first, readAt: first})
			bootstrap := admission(1, first, 0)
			if bootstrap["slot"] != int64(1) || bootstrap["kind"] != "read" {
				t.Fatalf("whole read of sequence 1 was not admitted by its slot: %v", bootstrap)
			}
			baseline := bootstrap["read_id"].(int64)

			applied := profileAdmissionRows{kind: "events", lastSeq: 2, slot: 2, observedAt: second, readAt: second}
			for _, observedAt := range []time.Time{second, second.Add(time.Microsecond)} {
				rows := applied
				rows.observedAt = observedAt
				record(rows)
				evidence := admission(2, second, baseline)
				slotObservedAt, _ := evidence["slot_observed_at"].(time.Time)
				if evidence["slot"] != int64(2) || evidence["kind"] != "events" || !slotObservedAt.Equal(observedAt) {
					t.Fatalf("sequence 2 with its slot observed at %s was not admitted: %v", observedAt, evidence)
				}
			}

			for _, refused := range []struct {
				name   string
				change func(*profileAdmissionRows)
			}{
				{"the previous commit's slot", func(rows *profileAdmissionRows) { rows.slot = 1 }},
				{"a cursor behind the commit", func(rows *profileAdmissionRows) { rows.lastSeq = 1 }},
				{"an owed whole read", func(rows *profileAdmissionRows) { rows.readReasons = []string{"gap"} }},
				{"a slot observed before the commit", func(rows *profileAdmissionRows) { rows.observedAt = second.Add(-time.Microsecond) }},
				{"a batch applied at another commit's time", func(rows *profileAdmissionRows) { rows.readAt = first }},
			} {
				rows := applied
				refused.change(&rows)
				record(rows)
				if evidence := admission(2, second, baseline); evidence != nil {
					t.Errorf("%s admitted sequence 2: %v", refused.name, evidence)
				}
			}
		})
	}
}
