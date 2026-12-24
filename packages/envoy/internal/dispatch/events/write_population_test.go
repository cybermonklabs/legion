package events

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDispatchWritePopulationReadsTheClosedDay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, to := populationTestDay(t)
	from := to.AddDate(0, 0, -1)
	horizon := NewHorizon(db.Pool)
	read := func() DispatchWritePopulation {
		t.Helper()
		got, err := ObserveDispatchWritePopulation(ctx, db.Pool, horizon, "EX", to)
		if err != nil {
			t.Fatalf("read population: %v", err)
		}
		return got
	}
	const emptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := read(); got.EventCount != 0 || got.PopulationSHA256 != emptySHA || got.ActorSHA256 != emptySHA ||
		!got.CoveredFrom.Equal(from) || !got.CoveredTo.Equal(to) || !got.ExpiresAt.Equal(to.AddDate(0, 0, 35)) || got.SchemaVersion != 2 {
		t.Fatalf("empty population = %+v, want the closed day and two empty hashes in the new receipt format", got)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	populationTestWrite(t, tx, "EX", from, `{"kind":"user","id":"ann"}`, false)
	at := from.Add(time.Hour + 1234*time.Microsecond)
	second := populationTestWrite(t, tx, "EX", at, `{"kind":"user","id":"bob","proven":true,"act":{"session":"s1","session_proven":true,"token_id":"t1","agent":"command-bar","run":"r1"}}`, false)
	third := populationTestWrite(t, tx, "EX", from, `{"kind":"user","id":"ann","act":null}`, false)
	populationTestWrite(t, tx, "EX", to, `{"kind":"user","id":"excluded"}`, false)
	populationTestWrite(t, tx, "ELSE", from, `{"kind":"user","id":"excluded"}`, false)
	populationTestWrite(t, tx, "", from, `{"kind":"user","id":"excluded"}`, false)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := read()
	if got.EventCount != 3 || got.PopulationSHA256 == emptySHA || got.ActorSHA256 == emptySHA {
		t.Fatalf("population = %+v, want three writes included with nonempty digests", got)
	}
	if _, err := db.Pool.Exec(ctx, `update events set actor = actor - 'act' where id = $1`, third); err != nil {
		t.Fatal(err)
	}
	noAct := read()
	if noAct.EventCount != got.EventCount || noAct.PopulationSHA256 != got.PopulationSHA256 || noAct.ActorSHA256 == got.ActorSHA256 {
		t.Fatalf("removing an explicit null: before %+v, after %+v; want only actor evidence to change", got, noAct)
	}
	if _, err := db.Pool.Exec(ctx, `update events set created_at=created_at+interval '1 millisecond' where id=$1`, second); err != nil {
		t.Fatal(err)
	}
	substitution := read()
	if substitution.EventCount != noAct.EventCount || substitution.PopulationSHA256 == noAct.PopulationSHA256 || substitution.ActorSHA256 != noAct.ActorSHA256 {
		t.Fatalf("same-count substitution: before %+v, after %+v; want a different population hash and the same actor evidence hash", noAct, substitution)
	}
}

func TestDispatchWritePopulationBindsTheCountedInputs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, to := populationTestDay(t)
	from := to.AddDate(0, 0, -1)
	if _, err := db.Pool.Exec(ctx, `insert into events (project_key,seq,type,actor,payload,notify,created_at)
		values ('ELSE',1,'project.created','{"kind":"system","id":"fixture"}','{}',false,$1),
		('EX',1,'artifact.approved','{"kind":"user","id":"ann","proven":true}',$2,false,$3)`,
		from.Add(-time.Second), `{"kind":"person","carries_version":null,"actor":{"kind":"user","id":"ann","proven":true},"reason":"explanation"}`, from); err != nil {
		t.Fatal(err)
	}
	read := func() DispatchWritePopulation {
		t.Helper()
		got, err := ObserveDispatchWritePopulation(ctx, db.Pool, NewHorizon(db.Pool), "EX", to)
		if err != nil || got.EventCount != 1 {
			t.Fatalf("closed day: %+v, %v", got, err)
		}
		return got
	}
	before := read()
	if _, err := db.Pool.Exec(ctx, `update events set payload=jsonb_set(payload,'{reason}','"other words"') where project_key='EX'`); err != nil {
		t.Fatal(err)
	}
	irrelevant := read()
	if before.ActorSHA256 != irrelevant.ActorSHA256 || before.PopulationSHA256 != irrelevant.PopulationSHA256 {
		t.Fatal("unrelated review text altered the count proof")
	}
	for _, mutation := range []struct {
		path  []string
		value string
	}{
		{[]string{"carries_version"}, `1`},
		{[]string{"actor", "id"}, `"another"`},
		{[]string{"actor", "proven"}, `false`},
		{[]string{"actor", "act"}, `null`},
	} {
		if _, err := db.Pool.Exec(ctx, `update events set payload=jsonb_set(payload,$1,$2::jsonb) where project_key='EX'`, mutation.path, mutation.value); err != nil {
			t.Fatal(err)
		}
		changed := read()
		if changed.PopulationSHA256 != before.PopulationSHA256 || changed.ActorSHA256 == irrelevant.ActorSHA256 {
			t.Errorf("changed %v without changing membership: the source proof must differ", mutation.path)
		}
		irrelevant = changed
	}
}

func TestDispatchWritePopulationRefusesTheMissingPrefixAfterReset(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, to := populationTestDay(t)
	to = to.AddDate(0, 0, -2)
	if _, err := db.Pool.Exec(ctx, `insert into events (project_key,seq,type,actor,payload,notify,created_at)
		values ('ELSE',1,'project.created','{"kind":"system","id":"fixture"}','{}',false,$1),
		('EX',1,'issue.updated','{"kind":"user","id":"ann"}','{}',false,$2)`, to.Add(-48*time.Hour), to.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	before, err := ObserveDispatchWritePopulation(ctx, db.Pool, NewHorizon(db.Pool), "EX", to)
	if err != nil || before.EventCount != 1 {
		t.Fatalf("positive control before reset: %+v, %v", before, err)
	}
	if _, err := db.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into events (project_key,seq,type,actor,payload,notify,created_at)
		values ('ELSE',1,'project.updated','{"kind":"system","id":"fixture"}','{}',false,$1)`, to.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, err := ObserveDispatchWritePopulation(ctx, db.Pool, NewHorizon(db.Pool), "EX", to)
	if err == nil || after.SchemaVersion != 0 {
		t.Fatalf("new process with a surviving suffix certified the lost day: %+v, %v", after, err)
	}
	later, err := ObserveDispatchWritePopulation(ctx, db.Pool, NewHorizon(db.Pool), "EX", to.AddDate(0, 0, 2))
	if err != nil || later.SchemaVersion == 0 || later.EventCount != 0 {
		t.Fatalf("later fully observed quiet day: %+v, %v", later, err)
	}
}

func TestDispatchWritePopulationRefusesAnUnprovedDay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, to := populationTestDay(t)
	from := to.AddDate(0, 0, -1)
	horizon := NewHorizon(db.Pool)
	refuse := func(project string, end time.Time, reason error) {
		t.Helper()
		got, err := ObserveDispatchWritePopulation(ctx, db.Pool, horizon, project, end)
		if !errors.Is(err, reason) || got != (DispatchWritePopulation{}) {
			t.Fatalf("population = %+v, %v, want no observation and %v", got, err, reason)
		}
	}
	refuse("MISSING", to, ErrWritePopulationScope)
	refuse("PRIVATE", to, ErrWritePopulationScope)
	refuse("EX", to.AddDate(0, 0, 2), ErrWritePopulationPending)
	late, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer late.Rollback(ctx)
	populationTestWrite(t, late, "EX", from, `{"kind":"user","id":"late"}`, false)
	later, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer later.Rollback(ctx)
	populationTestWrite(t, later, "ELSE", to, `{"kind":"system","id":"counter"}`, false)
	if err := later.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refuse("EX", to, ErrWritePopulationPending)
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := ObserveDispatchWritePopulation(ctx, db.Pool, horizon, "EX", to)
	if err != nil || got.EventCount != 1 {
		t.Fatalf("after the late commit: population = %+v, %v, want the committed event", got, err)
	}
	pending, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Rollback(ctx)
	populationTestWrite(t, pending, "EX", from, `{"kind":"user","id":"pending"}`, true)
	if err := pending.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refuse("EX", to, ErrWritePopulationPending)
}

func TestDispatchWritePopulationBoundsTheSelectedProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, to := populationTestDay(t)
	from := to.AddDate(0, 0, -1)
	if _, err := db.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('ELSE-1', 'ELSE', 1, 'Busy issue', '{"kind":"user","id":"ann"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	fill := func(first, last int) {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'ELSE-1', n, 'issue.updated', '{"kind":"system","id":"fixture"}', '{}', false, $1
			from generate_series($2::int, $3::int) n`, from, first, last); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	fill(1, 300_000)
	horizon := NewHorizon(db.Pool)
	started := time.Now()
	dense, err := ObserveDispatchWritePopulation(ctx, db.Pool, horizon, "ELSE", to)
	if err != nil || dense.EventCount != 300_000 {
		t.Fatalf("dense project = %+v, %v; want all 300,000 issue-owned events", dense, err)
	}
	t.Logf("enumerated and hashed 300,000 owned events in %s", time.Since(started))
	fill(300_001, 400_001)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	populationTestWrite(t, tx, "EX", from.Add(time.Hour), `{"kind":"user","id":"ann"}`, false)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	quiet, err := ObserveDispatchWritePopulation(ctx, db.Pool, horizon, "EX", to)
	if err != nil || quiet.EventCount != 1 {
		t.Fatalf("quiet project = %+v, %v; want its one event after the unrelated project's 400,001 events", quiet, err)
	}
	large, err := ObserveDispatchWritePopulation(ctx, db.Pool, horizon, "ELSE", to)
	if !errors.Is(err, ErrWritePopulationOversize) || large != (DispatchWritePopulation{}) {
		t.Fatalf("large project = %+v, %v; want no observation and the size refusal", large, err)
	}
}

func populationTestDay(t *testing.T) (*store.Store, time.Time) {
	t.Helper()
	db := storetest.Open(t)
	var day time.Time
	if err := db.Pool.QueryRow(t.Context(), `select date_trunc('day', clock_timestamp(), 'UTC')`).Scan(&day); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key, name, visibility, default_assignee)
		values ('EX', 'Example', 'public', 'ann'), ('PRIVATE', 'Private', 'private', 'ann'), ('ELSE', 'Other', 'public', 'ann')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `insert into events (project_key,seq,type,actor,payload,notify,created_at)
		values ('ELSE',0,'project.created','{"kind":"system","id":"fixture"}','{}',false,$1)`, day.AddDate(0, 0, -5)); err != nil {
		t.Fatal(err)
	}
	return db, day.UTC().AddDate(0, 0, -1)
}

func populationTestWrite(t *testing.T, tx pgx.Tx, project string, at time.Time, actor string, pending bool) int64 {
	t.Helper()
	var owner *string
	if project != "" {
		owner = &project
	}
	broker := NewBroker()
	event := model.Event{ProjectKey: owner, Type: "project.updated", Actor: model.Actor{Kind: "user", ID: "ann"}, Payload: map[string]any{"pending": pending}}
	if owner == nil {
		event.Type, event.Payload = model.StepRecordedEventType, model.StepRecordedEventPayload{StepRecord: model.StepRecord{Issue: "EX-1"}}
	}
	written, err := broker.Append(t.Context(), tx, event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `update events set created_at = $2, actor = $3::jsonb where id = $1`, written.ID, at, actor); err != nil {
		t.Fatal(err)
	}
	return written.ID
}
