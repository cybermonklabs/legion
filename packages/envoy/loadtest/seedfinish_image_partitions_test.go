package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// readGraphsAfter gives what the readiness of the meaning graphs says once change ran, and takes
// the change back.
func readGraphsAfter(t *testing.T, db *store.Store, change string) string {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), change, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("%s: %v", change, err)
	}
	var answer string
	if err := tx.QueryRow(t.Context(), imageGraphsSQL).Scan(&answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

const privacyPreparationOf = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
	select 'LATER', revision, state, 'alice', now() from unnest(array[%s]) with ordinality as s(state, revision);`

// TestTheReadinessAsksForThePartitionsThatThisServerGives: on the server's own schema a project that
// the server hides (store.HiddenProjectSQL) needs no partition and may keep none, and every other
// project needs one, whatever a copy was told of it. A schema without the migration that stands for
// this rule fails the first case.
func TestTheReadinessAsksForThePartitionsThatThisServerGives(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	const project = `insert into projects (key, name, default_assignee, visibility) values ('%s', 'Fixture', 'alice', '%s');`
	imageFixtureExec(t, db, fmt.Sprintf(project, "SHOWN", "public"))
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		batch, err := db.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Done || batch.Paused {
			break
		}
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	const attach = `create table meaning_vectors_p_later partition of meaning_vectors for values in ('LATER');`
	const noPartition = "pending:LATER has no partition (this server gives one to each project that is not private)"
	const stands = "pending:LATER still has its partition (this server takes it from a private project)"
	private, public := fmt.Sprintf(project, "LATER", "private"), fmt.Sprintf(project, "LATER", "public")
	for name, c := range map[string]struct{ change, want string }{
		"private without a partition":                            {private, "ready"},
		"private with a partition":                               {private + attach, stands},
		"public without a partition, private for the copy alone": {public, noPartition},
		"its preparation stands, without a partition":            {public + fmt.Sprintf(privacyPreparationOf, "'cancelled', 'preparing'"), "ready"},
		"its preparation stands, with a partition":               {public + attach + fmt.Sprintf(privacyPreparationOf, "'preparing'"), stands},
		"its newest preparation is cancelled, no partition":      {public + fmt.Sprintf(privacyPreparationOf, "'preparing', 'cancelled'"), noPartition},
		"its preparation is committed, without a partition":      {public + fmt.Sprintf(privacyPreparationOf, "'committed'"), "ready"},
		"no project besides the one whose graphs are all built":  {"select 1", "ready"},
	} {
		if got := readGraphsAfter(t, db, c.change); got != c.want {
			t.Errorf("%s: the readiness says %q, want %q", name, got, c.want)
		}
	}
	for _, state := range []string{"'preparing'", "'cancelled'", "'committed'", "'cancelled', 'preparing'", "'preparing', 'cancelled'"} {
		for _, project := range []string{private, public} {
			change := project + fmt.Sprintf(privacyPreparationOf, state)
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var hidden bool
			if _, err := tx.Exec(ctx, change, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `select `+store.HiddenProjectSQL+` from public.projects p where p.key = 'LATER'`).Scan(&hidden); err != nil {
				t.Fatal(err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if got := readGraphsAfter(t, db, change); (got == "ready") != hidden {
				t.Errorf("the server hides the project %t and the readiness says %q after %s", hidden, got, change)
			}
		}
	}

	imageFixtureExec(t, db, public)
	clock := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	fin := seedFinisher{timeout: 4 * time.Second, poll: 2 * time.Second, now: func() time.Time { return clock }, lg: log.New(io.Discard, "", 0),
		sleep: func(_ context.Context, d time.Duration) bool { clock = clock.Add(d); return true }}
	for _, work := range imageSeedWorks {
		if work.name != "meaning_vectors" {
			continue
		}
		if err := fin.waitImageWork(ctx, db.Pool, work); err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(noPartition, "pending:")) {
			t.Errorf("a wait that ends at its limit says %v, want the project and the rule named", err)
		}
	}
}

// migrationHidingProjects is the migration by which readiness-graphs.sql knows a server that gives a
// hidden project no partition.
const migrationHidingProjects = 20261229064000

// TestTheReadinessAsksAnOlderServerForEveryPartition: a server that hides no project gives a private
// one its partition too, and never takes it away. A recorded server that hides projects is none of these:
// TestTheReadinessAsksForThePartitionsThatThisServerGives holds its rule.
func TestTheReadinessAsksAnOlderServerForEveryPartition(t *testing.T) {
	t.Parallel()
	older := 0
	for _, commit := range fillCompatibilityServers(t) {
		db := openFillCompatibilityDatabase(t, commit)
		var hides bool
		if err := db.Pool.QueryRow(t.Context(), `select exists (select from public.schema_migrations where version = $1)`, migrationHidingProjects).Scan(&hides); err != nil {
			t.Fatal(err)
		}
		if hides {
			continue
		}
		older++
		partition, _ := settleImageFixture(t, db)
		var project string
		if err := db.Pool.QueryRow(t.Context(), `select key from projects where meaning_vectors_partition_name(key) = $1`, partition).Scan(&project); err != nil {
			t.Fatal(err)
		}
		private := `update projects set visibility = 'private';`
		if got := readGraphsAfter(t, db, private); got != "ready" {
			t.Errorf("%s: a private project with its partition reads %q, want ready", commit, got)
		}
		if got, want := readGraphsAfter(t, db, private+`alter table meaning_vectors detach partition `+pgx.Identifier{partition}.Sanitize()), "pending:"+project+" has no partition (this server gives one to each project)"; got != want {
			t.Errorf("%s: a private project without a partition reads %q, want %q", commit, got, want)
		}
	}
	if older == 0 {
		t.Fatal("each recorded server hides private projects, so no older one was asked")
	}
}
