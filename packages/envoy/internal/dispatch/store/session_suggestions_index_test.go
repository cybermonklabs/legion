package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFirstSessionUseReadsOnlyTheSuggestionsOfItsSession(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedContentProjects(t, database)
	useSessionIn := func(t *testing.T, q Queryer, session, project string) {
		t.Helper()
		if _, err := RecordSessionUse(ctx, q, SessionUse{Session: session, Person: "carol", Project: project, Projects: []string{project}, Broker: true}); err != nil {
			t.Fatalf("record the first use of the session %s: %v", session, err)
		}
	}
	requireSuggestions := func(t *testing.T, q Queryer, want string) {
		t.Helper()
		var held string
		if err := q.QueryRow(ctx, `select string_agg(offered.suggestion || ' x' || offered.times, E'\n' order by offered.suggestion collate "C")
			from (select concat_ws(' ', suggested_kind, case when suggested_kind <> 'ask' then suggested_id end, project_key,
					target_project_keys::text, target_owner_required::text, target_parties::text) as suggestion, count(*) as times
				from write_suggestions group by 1) offered`).Scan(&held); err != nil {
			t.Fatalf("read the stored suggestions: %v", err)
		}
		if held != want {
			t.Errorf("the suggestions hold\n%s\nwant\n%s", held, want)
		}
	}

	useSessionIn(t, database.Pool, "elsewhere", "BETA")
	// The asks' ids are distinct, as most stored ids are, because a generic plan estimates its rows from their number.
	// The session and the issue share an id, so that only the kind tells their suggestions apart. That session has no
	// row until its first use, so its suggestion names an owner without a person.
	contentExec(t, database, `insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
		select 'issue', 'KEYCASE-1', 'user', 'carol', 'related', 0, offered.kind, offered.id, offered.issue
		from (
			select 'ask', gen_random_uuid()::text, 'KEYCASE-2' from generate_series(1, 400)
			union all select 'session', 'elsewhere', null from generate_series(1, 100)
			union all values ('issue', 'KEYCASE-2', 'KEYCASE-2'), ('session', 'KEYCASE-2', null)
		) offered (kind, id, issue)`)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze write_suggestions`); err != nil {
		t.Fatalf("analyze write_suggestions: %v", err)
	}
	requireSuggestions(t, database.Pool, `ask SEEDA {SEEDB} false {} x400
issue KEYCASE-2 SEEDA {SEEDB} false {} x1
session KEYCASE-2 SEEDA {} true {} x1
session elsewhere SEEDA {BETA} false {} x100`)

	for _, index := range []struct {
		name    string
		dropped bool
		read    int64
	}{
		{name: "with the index", read: 1},
		{name: "control without the index", dropped: true, read: 502},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			t.Run(index.name+" under "+mode, func(t *testing.T) {
				tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
				exec := func(statement string) {
					t.Helper()
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
				}
				touched := func() (read, updated int64) {
					t.Helper()
					if err := tx.QueryRow(ctx, `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0), coalesce(n_tup_upd, 0)
						from pg_stat_xact_user_tables where relid = 'public.write_suggestions'::regclass`).Scan(&read, &updated); err != nil {
						t.Fatalf("count the rows of write_suggestions that the transaction touched: %v", err)
					}
					return read, updated
				}
				exec(`set local plan_cache_mode = ` + mode)
				if index.dropped {
					exec(`drop index if exists write_suggestions_session`)
					exec(`drop index write_suggestions_suggested`)
				}

				readBefore, updatedBefore := touched()
				useSessionIn(t, tx, "KEYCASE-2", "ALPHA")
				readAfter, updatedAfter := touched()

				if read := readAfter - readBefore; read != index.read {
					t.Errorf("the first use read %d rows of write_suggestions, want %d", read, index.read)
				}
				if updated := updatedAfter - updatedBefore; updated != 1 {
					t.Errorf("the first use updated %d rows of write_suggestions, want 1", updated)
				}
				requireSuggestions(t, tx, `ask SEEDA {SEEDB} false {} x400
issue KEYCASE-2 SEEDA {SEEDB} false {} x1
session KEYCASE-2 SEEDA {ALPHA} false {} x1
session elsewhere SEEDA {BETA} false {} x100`)
			})
		}
	}
}
