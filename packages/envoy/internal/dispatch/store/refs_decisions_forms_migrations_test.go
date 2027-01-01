package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	beforeRefsDecisionsForms      = 20261125005337
	lastRefsDecisionsFormsTrigger = 20261126040500
)

func TestTheRefsDecisionsFormsSeedOwesTextStoredBeforeItInItsOwnQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeRefsDecisionsForms)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	assertOwedIn(t, store, "refs_decisions_forms_seed_owed",
		owedSource{"artifact", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
	assertOwedIn(t, store, "refs_decisions_forms_owed")
}

func TestTheRefsDecisionsFormsSeedLeavesWhatTheRelayAlreadyOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, lastRefsDecisionsFormsTrigger)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	if _, err := store.Pool.Exec(ctx, `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, fixture.comment); err != nil {
		t.Fatalf("settle the comment's row as an older build does: %v", err)
	}
	owed := assertOwedIn(t, store, "refs_decisions_forms_owed", owedSource{"comment", fixture.comment})
	enqueued := owed[owedSource{"comment", fixture.comment}]

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	if _, err := store.Pool.Exec(ctx, `
		update refs_decisions_forms_owed set enqueued_at = enqueued_at + interval '1 second'
		where kind = 'comment' and id = $1::uuid
	`, fixture.comment); err != nil {
		t.Fatalf("plant a changed relay timestamp: %v", err)
	}
	after := assertOwedIn(t, store, "refs_decisions_forms_owed", owedSource{"comment", fixture.comment})
	if at := after[owedSource{"comment", fixture.comment}]; !at.Equal(enqueued) {
		t.Fatalf("the seed moved the relayed comment's enqueued_at to %v, want the relay's %v", at, enqueued)
	}
	assertOwedIn(t, store, "refs_decisions_forms_seed_owed",
		owedSource{"artifact", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
}

func TestAWriteOfTheReleaseBeforeNeverWaitsForTheSeed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, lastRefsDecisionsFormsTrigger)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	seedSQL, err := migrationFiles.ReadFile("migrations/20261126040600_refs_decisions_forms_seed.up.sql")
	if err != nil {
		t.Fatalf("read the seed: %v", err)
	}
	seed, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer seed.Rollback(ctx)
	if _, err := seed.Exec(ctx, string(seedSQL)); err != nil {
		t.Fatalf("run the seed without committing it: %v", err)
	}

	writes := make(chan error, 2)
	go func() {
		_, err := store.Pool.Exec(ctx, `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, fixture.comment)
		writes <- err
	}()
	go func() {
		_, err := store.Pool.Exec(ctx, `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
			values ($1::uuid, 'b1', 'node#b1', 'artifact', 'CORE-1/decisions-md', 1)
		`, fixture.document)
		writes <- err
	}()
	for range 2 {
		if err := testwait.Receive[error](t, "a write of the release before to commit while the seed's transaction is open", writes); err != nil {
			t.Fatalf("a write of the release before failed while the seed was open: %v", err)
		}
	}
	live := owedSource{"comment", fixture.comment}
	relayed := assertOwedIn(t, store, "refs_decisions_forms_owed", live, owedSource{"artifact", fixture.document})
	assertOwedIn(t, store, "refs_decisions_forms_seed_owed")

	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}

	assertOwedIn(t, store, "refs_decisions_forms_seed_owed",
		owedSource{"artifact", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
	after := assertOwedIn(t, store, "refs_decisions_forms_owed", live, owedSource{"artifact", fixture.document})
	for source, at := range relayed {
		if !after[source].Equal(at) {
			t.Fatalf("the seed's commit moved the live row of %v from %v to %v", source, at, after[source])
		}
	}
}

func TestTheRefsDecisionsFormsSeedRunsAfterEveryTriggerOfTheQueue(t *testing.T) {
	t.Parallel()
	var seed int
	triggers := map[string]int{}
	for _, migration := range shippedMigrations(t) {
		switch {
		case strings.HasSuffix(migration.Name, "_refs_decisions_forms_seed.up.sql"):
			seed = migration.Version
		case strings.Contains(migration.Name, "decisions_forms_insert_trigger"),
			strings.HasSuffix(migration.Name, "_refs_forms_decisions_relay_trigger.up.sql"):
			triggers[migration.Name] = migration.Version
		}
	}
	if seed == 0 || len(triggers) != 5 {
		t.Fatalf("the shipped set holds the seed at %d and the triggers %v, want the seed and the relay with each of the four insert triggers", seed, triggers)
	}
	for name, version := range triggers {
		if version >= seed {
			t.Errorf("%s (%d) is not before the seed (%d): the seed must run after every trigger, as the forms queue's does", name, version, seed)
		}
	}
}

func TestTheRefsFormsDeleteRelaysToTheDecisionsQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const queue = "refs_decisions_forms_owed"
	comment := owedSource{"comment", fixture.comment}
	assertOwedIn(t, store, queue)

	write("delete nothing", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid and enqueued_at < '2000-01-01'`, fixture.comment)
	assertOwedIn(t, store, queue)

	write("settle the comment as an older build does", `
		with grammar as (delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_forms_owed where kind = 'comment' and id = $1::uuid
	`, fixture.comment)
	owed := assertOwedIn(t, store, queue, comment)

	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`, fixture.comment)
	write("settle it again", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, fixture.comment)
	if at := readOwedIn(t, store, queue)[comment]; !at.Equal(owed[comment]) {
		t.Fatalf("a second settle moved the relayed comment's enqueued_at to %v, want %v", at, owed[comment])
	}

	write("drain the queue", `delete from refs_decisions_forms_owed`)
	var gone string
	if err := store.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&gone); err != nil {
		t.Fatalf("draw a uuid: %v", err)
	}
	write("owe the gone sources and the direct message", `
		insert into refs_forms_owed (kind, id) values
			('artifact', $1::uuid), ('ask', $1::uuid), ('comment', $1::uuid), ('message', $1::uuid), ('message', $2::uuid)
	`, gone, fixture.direct)
	write("settle them", `delete from refs_forms_owed where id in ($1::uuid, $2::uuid)`, gone, fixture.direct)
	assertOwedIn(t, store, queue)

	write("owe every source", `
		insert into refs_forms_owed (kind, id) values
			('artifact', $1::uuid), ('ask', $2::uuid), ('comment', $3::uuid), ('message', $4::uuid)
		on conflict (kind, id) do nothing
	`, fixture.document, fixture.ask, fixture.comment, fixture.message)
	write("settle every row", `delete from refs_forms_owed`)
	assertOwedIn(t, store, queue,
		owedSource{"artifact", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
}

func TestAClearOfTheRelayedRowBesideItsDeleteLeavesTheRowOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	comment := owedSource{"comment", fixture.comment}
	const queue = "refs_decisions_forms_owed"
	write := func(what, query string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, fixture.comment); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	write("settle the comment's row", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`)
	assertOwedIn(t, store, queue, comment)
	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`)

	write("settle it with the clear beside the delete", `
		with cleared as (delete from refs_decisions_forms_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_forms_owed where kind = 'comment' and id = $1::uuid
	`)
	assertOwedIn(t, store, queue, comment)

	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`)
	write("settle it", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`)
	write("clear the row in a statement of its own", `delete from refs_decisions_forms_owed where kind = 'comment' and id = $1::uuid`)
	assertOwedIn(t, store, queue)
}

func TestABlockTablesInsertOfTheRetiredDocumentsEdgeOwesItsOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	const queue = "refs_decisions_forms_owed"
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	write("drain the queues", `delete from refs_forms_owed; delete from refs_decisions_forms_owed`)
	insert := func(table, column string) string {
		extraColumn, extraValue := "", ""
		if table == "block_refs" {
			extraColumn, extraValue = ", created_version", ", 1"
		}
		return fmt.Sprintf(`
			insert into %s (%s, block_id, from_node, to_kind, to_id%s)
			values ($1::uuid, 'b1', 'node#b1', $2, $3%s)
			on conflict do nothing`, table, column, extraColumn, extraValue)
	}

	for _, owner := range []struct {
		table, column, kind, id string
	}{
		{"block_refs", "artifact_id", "artifact", fixture.document},
		{"comment_block_refs", "comment_id", "comment", fixture.comment},
		{"message_block_refs", "message_id", "message", fixture.message},
		{"ask_block_refs", "ask_id", "ask", fixture.ask},
	} {
		source := owedSource{owner.kind, owner.id}
		query := insert(owner.table, owner.column)

		for _, target := range [][2]string{{"issue", "CORE-1"}, {"artifact", "CORE-1/spec"}, {"block", "CORE-1/decisions-md#b1"}, {"artifact", "CORE-1/decisions-md-notes"}} {
			write(owner.table+" "+target[0]+" "+target[1], query, owner.id, target[0], target[1])
		}
		assertOwedIn(t, store, queue)

		write(owner.table+" retired document", query, owner.id, "artifact", "CORE-1/decisions-md")
		assertOwedIn(t, store, queue, source)

		write("clear the row", `delete from refs_decisions_forms_owed`)
		write(owner.table+" retired document again", query, owner.id, "artifact", "CORE-1/decisions-md")
		assertOwedIn(t, store, queue)

		write(owner.table+" a project's retired document", query, owner.id, "artifact", "CORE/decisions-md")
		owed := assertOwedIn(t, store, queue, source)
		write(owner.table+" an agent's retired document", query, owner.id, "artifact", "agent/s1/decisions-md")
		if at := readOwedIn(t, store, queue)[source]; !at.Equal(owed[source]) {
			t.Fatalf("%s: a second insert moved the owed row's enqueued_at to %v, want %v", owner.table, at, owed[source])
		}
		write("clear the row", `delete from refs_decisions_forms_owed`)
	}

	write("two blocks in one statement", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values
			($1::uuid, 'b2', 'node#b2', 'artifact', 'CORE-1/decisions-md', 1),
			($1::uuid, 'b3', 'node#b3', 'artifact', 'CORE-1/decisions-md', 1),
			($1::uuid, 'b3', 'node#b3', 'issue', 'CORE-1', 1)
	`, fixture.document)
	assertOwedIn(t, store, queue, owedSource{"artifact", fixture.document})
	write("clear the row", `delete from refs_decisions_forms_owed`)

	write("upsert", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version, to_types)
		values ($1::uuid, 'b2', 'node#b2', 'artifact', 'CORE-1/decisions-md', 1, array['spec'])
		on conflict (artifact_id, block_id, to_kind, to_id, kind) do update set to_types = excluded.to_types
	`, fixture.document)
	assertOwedIn(t, store, queue)

	write("a direct message's edge", insert("message_block_refs", "message_id"), fixture.direct, "artifact", "CORE-1/decisions-md")
	assertOwedIn(t, store, queue)
}

func TestTheRefsDecisionsFormsDrainReadsItsIndexesInOrder(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	for _, queue := range []string{"refs_decisions_forms_owed", "refs_decisions_forms_seed_owed"} {
		requireOwedReadFollowsItsIndex(t, store, queue)
	}
}
