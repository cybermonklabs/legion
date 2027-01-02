package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const chainDocument = "9c000000-0000-4000-8000-000000000001"

func chainRow(n int) string { return fmt.Sprintf("md5('chain-%d')::uuid", n) }

func storeOldChain(t *testing.T, database *Store, table string, length int, newestFirst bool) {
	t.Helper()
	order := "n"
	if newestFirst {
		order = "n desc"
	}
	insert := `insert into messages (id, target, author, body, created_at, in_reply_to, replies_to_quote)
		select md5('chain-' || n)::uuid, 'session:chain-reader',
			jsonb_build_object('kind', 'session', 'id', 'chain-writer', 'project', case n when 1 then 'SEEDB' else 'SEEDA' end),
			'message ' || n, '2026-01-01'::timestamptz + n * interval '1 minute',
			case when n > 1 then md5('chain-' || n - 1)::uuid end, case when n > 1 then 'message' end
		from generate_series(1, $1::int) n order by ` + order
	if table == "check_results" {
		changeRow(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, ref_key)
			values ($1, 'KEYCASE-1', 'SEEDA', 'verification', 'verification.md', 'doc', '{"kind":"user","id":"carol"}', 'KEYCASE-1/verification')`, chainDocument)
		insert = `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, commit_sha, carried_from, verdict, actor, created_at)
			select md5('chain-' || n)::uuid, case n when 1 then 'KEYCASE-2' else 'KEYCASE-1' end, 'KEYCASE-1', '` + chainDocument + `', 'chain', 1, 'x',
				'tester', lpad(to_hex(n), 40, '0'), case when n > 1 then lpad(to_hex(n - 1), 40, '0') end, 'pass',
				'{"kind":"user","id":"carol"}', '2026-01-01'::timestamptz + n * interval '1 minute'
			from generate_series(1, $1::int) n order by ` + order
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), insert, length)
		return err
	}); err != nil {
		t.Fatalf("store an old chain of %s: %v", table, err)
	}
}

func chainKeys(t *testing.T, database *Store, table string) (filled, copying int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where not (`+RowSecurityClasses.unfilledRow(table, "t")+`)),
		count(*) filter (where 'SEEDB' = any(t.target_project_keys)) from `+table+` t`).Scan(&filled, &copying); err != nil {
		t.Fatal(err)
	}
	return filled, copying
}

func fillClock(t *testing.T, database *Store) *clocktest.Fake {
	t.Helper()
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	return clock
}

// TestTheKeyFillFinishesAChainOfAnswersInWhateverOrderItIsStored: a fill's transaction ends after half the server's
// deadlock_timeout, so no row may need its whole chain in one, and no answer may need a pass over the table of its own.
func TestTheKeyFillFinishesAChainOfAnswersInWhateverOrderItIsStored(t *testing.T) {
	t.Parallel()
	const chainLength = 500
	for _, table := range []string{"messages", "check_results"} {
		for _, newestFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/newest first=%t", table, newestFirst), func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				fillClock(t, database)
				seedContentProjects(t, database)
				storeOldChain(t, database, table, chainLength, newestFirst)
				changeRow(t, database, `create sequence fill_passes;
					create function fill_pass() returns trigger language plpgsql as $$ begin perform nextval('fill_passes'); return null; end $$;
					create trigger fill_pass after update of next_block on key_fills for each row when (new.next_block = 0 and new.stale = 0) execute function fill_pass()`)
				if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{table: table}}); err != nil {
					t.Fatalf("fill the chain: %v", err)
				}
				if filled, copying := chainKeys(t, database, table); filled != chainLength || copying != chainLength-1 {
					t.Errorf("%d rows have keys and %d hold the project of the first, want %d and %d", filled, copying, chainLength, chainLength-1)
				}
				if record := readKeyFill(t, database, table); !record.done {
					t.Errorf("the fill reads %+v, want done", record)
				}
				var passes int
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(pg_sequence_last_value('fill_passes'), 0)`).Scan(&passes); err != nil {
					t.Fatal(err)
				}
				if passes >= 10 {
					t.Errorf("the fill walked %s %d times for a chain of %d, want a number that does not grow with the chain", table, passes, chainLength)
				}
			})
		}
	}
}

// TestAReplyWrittenWhileTheFillRunsHasItsKeysBeforeTheFillIsDone: the message that it quotes has none when it is
// written, so its own insert cannot give it all of its keys.
func TestAReplyWrittenWhileTheFillRunsHasItsKeysBeforeTheFillIsDone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	fillClock(t, database)
	seedContentProjects(t, database)
	storeOldChain(t, database, "messages", 5, true)
	const reply = "9c000000-0000-4000-8000-000000000002"
	written := false
	around := func(ctx context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		var began bool
		if readErr := database.Pool.QueryRow(ctx, `select exists (select from key_fills where table_name = 'messages' and filled > 0)`).Scan(&began); readErr != nil {
			t.Fatal(readErr)
		}
		if written || !began {
			return done, err
		}
		written = true
		if done {
			t.Fatal("the fill was done before the reply was written")
		}
		var unfilled bool
		if readErr := database.Pool.QueryRow(ctx, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote)
			select $1, 'session:chain-reader', '{"kind":"session","id":"chain-writer","project":"SEEDA"}', 'late', quoted.id, 'message'
			from messages quoted where quoted.target_project_keys is null order by quoted.created_at desc limit 1
			returning target_project_keys is null`, reply).Scan(&unfilled); readErr != nil || !unfilled {
			t.Fatalf("write a reply to a message without keys: unfilled=%t (%v)", unfilled, readErr)
		}
		return done, err
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{table: "messages", around: around}}); err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Fatal("no reply was written while the fill ran")
	}
	if filled, copying := chainKeys(t, database, "messages"); filled != 6 || copying != 5 {
		t.Errorf("%d rows have keys and %d hold the project of the first, want 6 and 5", filled, copying)
	}
	if record := readKeyFill(t, database, "messages"); !record.done {
		t.Errorf("the fill reads %+v, want done", record)
	}
}

// TestAReplyWhoseSessionGetsItsProjectLaterLeavesTheFillAnEnd: the fill reads a direct reply again although it has its
// keys, because its people follow the message above it, and its own update must find nothing left to change there.
func TestAReplyWhoseSessionGetsItsProjectLaterLeavesTheFillAnEnd(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	fillClock(t, database)
	seedContentProjects(t, database)
	const question, reply = "9c000000-0000-4000-8000-000000000003", "9c000000-0000-4000-8000-000000000004"
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('messages', now()) on conflict (table_name) do update set started_at = excluded.started_at`)
	changeRow(t, database, `insert into agent_sessions (id) values ('late session')`)
	changeRow(t, database, `insert into messages (id, target, author, body) values ($1, 'session:late session', '{"kind":"user","id":"carol"}', 'Can this ship?')`, question)
	changeRow(t, database, `insert into messages (id, target, author, body, in_reply_to) values ($1, 'person:carol', '{"kind":"session","id":"late session"}', 'Yes.', $2)`, reply, question)
	const keys = `select to_jsonb(t) from messages t where id = $1`
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), keys, reply), `{"project_key":null,"owner":"session:late session"}`)
	changeRow(t, database, `update agent_sessions set project_key = 'SEEDB', placed_by_broker = true where id = 'late session'`)

	batches := 0
	around := func(_ context.Context, batch func() (bool, error)) (bool, error) {
		if batches++; batches > 20 {
			return false, errors.New("the fill of messages has not ended after 20 batches")
		}
		return batch()
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{table: "messages", around: around}}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), keys, reply), `{"project_key":null,"owner":"session:late session"}`)
}

// TestAnEditOfAnOldMessageStampsNoneOfItsAnswers: while the fill is paused part way, a person's request writes the row that
// it changes and not the conversation below it. The control removes the condition and the first-key return.
func TestAnEditOfAnOldMessageStampsNoneOfItsAnswers(t *testing.T) {
	t.Parallel()
	const length = 30
	for _, guarded := range []bool{true, false} {
		t.Run(map[bool]string{true: "with the condition", false: "without the condition"}[guarded], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			facts.LetRowsDiffer(t, database.Pool)
			seedContentProjects(t, database)
			storeOldChain(t, database, "messages", length, false)
			changeRow(t, database, `insert into key_fills (table_name, started_at) values ('messages', now()) on conflict (table_name) do update set started_at = excluded.started_at`)
			want := 1
			if !guarded {
				want = length
				var installed string
				if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.messages_row_security_propagate()'::regprocedure)`).Scan(&installed); err != nil {
					t.Fatal(err)
				}
				unguarded := strings.ReplaceAll(installed, " and not ("+RowSecurityClasses.unfilledRow("messages", "p")+")", "")
				if unguarded == installed {
					t.Fatal("the installed propagation of messages holds no condition to remove")
				}
				changeRow(t, database, unguarded)
				passFirstKeysOnAtOnce(t, database, "messages")
			}
			changeRow(t, database, `update messages set body = 'edited' where id = `+chainRow(1))
			if filled, _ := chainKeys(t, database, "messages"); filled != want {
				t.Errorf("the edit gave %d messages their keys, want %d", filled, want)
			}
		})
	}
}
