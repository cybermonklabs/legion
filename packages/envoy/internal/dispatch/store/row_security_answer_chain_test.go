package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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

// TestAnEditOfAnOldMessageStampsNoneOfItsAnswers: while the fill is paused, a person's request writes the row that it
// changes and not the conversation below it. The control removes the condition, and the return at
// first keys, from the installed propagation.
func TestAnEditOfAnOldMessageStampsNoneOfItsAnswers(t *testing.T) {
	t.Parallel()
	const length = 30
	for _, guarded := range []bool{true, false} {
		t.Run(map[bool]string{true: "with the condition", false: "without the condition"}[guarded], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			storeOldChain(t, database, "messages", length, false)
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
