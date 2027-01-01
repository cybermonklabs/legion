//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheFirstKeysOfOldRowsDeadlockWithNoOtherWriter: before any fill has begun, a request that gives rows their first
// keys, or the first second projects of a reply whose quoted message was an old row, and a writer that takes the same rows
// in the opposite order both commit. The control passes first keys on at once, in each table on the way from the changed row
// to the one that the other writer holds.
func TestTheFirstKeysOfOldRowsDeadlockWithNoOtherWriter(t *testing.T) {
	t.Parallel()
	for _, pair := range firstKeysPairs() {
		for _, atOnce := range []bool{false, true} {
			t.Run(pair.name+map[bool]string{false: "", true: ", first keys passed on at once"}[atOnce], func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openTestStore(t)
				seedContentProjects(t, database)
				if atOnce {
					for _, table := range append([]string{pair.table}, pair.onTheWay...) {
						passFirstKeysOnAtOnce(t, database, table)
					}
				}
				pair.plant(t, database)
				requireFilled(t, database, pair.table, pair.filled)

				requestErr, otherErr := pair.meet(t, ctx, database)
				if atOnce {
					if !ReadSQLState(requestErr).Is(pgerrcode.DeadlockDetected) && !ReadSQLState(otherErr).Is(pgerrcode.DeadlockDetected) {
						t.Fatalf("control: the request ended with %v and the other writer with %v, want SQLSTATE %s for one of them", requestErr, otherErr, pgerrcode.DeadlockDetected)
					}
					return
				}
				if requestErr != nil || otherErr != nil {
					t.Fatalf("the request ended with %v and the other writer with %v, want both to commit", requestErr, otherErr)
				}
				requireFilled(t, database, pair.table, pair.rows)
			})
		}
	}
}

// A block's result names its document, which no table here holds; check_results_check_node refuses a row that names
// neither a document nor a check node's revision.
var rowsWithSecondProjects = map[string]map[string]any{
	"check_results":        {"check_artifact_id": "95000000-0000-4000-8000-000000000a01", "commit_sha": strings.Repeat("0", 40), "verdict": "pass", "role": ""},
	"comments":             {"direct_session_id": "worker", "author": map[string]any{"kind": "user", "id": "carol"}},
	"definitions":          {"ask_id": firstKeysOne},
	"events":               {"type": "issue.updated", "issue_key": "KEYCASE-1", "actor": map[string]any{"kind": "user", "id": "carol"}},
	"going_plan_rows":      {"state": "waiting"},
	"going_plans":          {"plan": 1, "step": 1, "state": "waiting"},
	"going_request_posts":  {"message_id": firstKeysOne},
	"going_runs":           {"kind": "new_issue", "level": "fast", "line": "ask", "mode": "ask", "state": "queued"},
	"messages":             {"issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}},
	"search_text_versions": {"kind": "issue", "project_key": "ALPHA", "body_from": "row"},
}

// TestOnlyTheFirstSecondProjectsOfARowLeaveItFreeForTheRowsThatNameIt asks each table that passes its second projects on.
// A stamp of a row below takes a key share lock on the row that it names, so that lock, asked for beside the open change,
// says whether the change holds such a writer up.
func TestOnlyTheFirstSecondProjectsOfARowLeaveItFreeForTheRowsThatNameIt(t *testing.T) {
	t.Parallel()
	const known = `target_owner_required = false, target_parties = '{}', target_project_keys = `
	classes := contentNewestRegistry()
	installed := activePropagationTables(classes)
	database := openTestStore(t)
	seedContentProjects(t, database)
	asked := 0
	for _, name := range installed {
		steps := slices.DeleteFunc(classes.propagationSteps(name, installed), func(step propagationStep) bool { return !step.above && classes[name].FixedKeys != "" })
		if classes[name].TargetOnly || !classes[name].HasTargets() || len(steps) == 0 {
			continue
		}
		asked++
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			home := classes[name].KeyColumn()
			row := map[string]any{home: "ALPHA"}
			maps.Copy(row, rowsWithSecondProjects[name])
			plant(t, database, name, row)
			stamps := readNames(t, database.Pool, `select tgname::text from pg_trigger where tgrelid = 'public.`+name+`'::regclass and tgname like 'zz\_row\_security\_stamp%'`)
			if len(stamps) < 2 {
				t.Fatalf("%s has the stamps %v, want one for a write and one for a row without keys", name, stamps)
			}
			for _, trigger := range stamps {
				changeRow(t, database, `alter table `+name+` disable trigger `+trigger)
			}
			type lockedChange struct {
				name, stored string
				begun        bool
				update       string
				free         bool
			}
			changes := []lockedChange{
				{"the first second projects", `null`, false, known + `'{}'`, true},
				{"the first second projects once the fill below has begun", `null`, true, known + `'{}'`, false},
				{"the first second projects and another home", `null`, false, known + `'{}', ` + home + ` = 'BETA'`, false},
				{"other second projects", `'{ALPHA}'`, false, known + `'{BETA}'`, false},
			}
			if classes.HoldsOwner(name) {
				changes = append(changes,
					lockedChange{"the first second projects and another owner", `null`, false, known + `'{}', owner = 'person:dave'`, false},
					lockedChange{"the first second projects and other parties", `null`, false, known + `'{}', ` + classes[name].PartiesColumn() + ` = '{person:dave}'`, false})
			}
			for _, change := range changes {
				changeRow(t, database, `update `+name+` set `+known+change.stored)
				changing, changingPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if change.begun {
					if _, err := changing.Exec(ctx, `insert into key_fills (table_name, started_at) values ($1, now())`, steps[0].table); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := changing.Exec(ctx, `update `+name+` set `+change.update); err != nil {
					t.Fatalf("%s: %v", change.name, err)
				}
				below, belowPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				locked := startRowSecurityStatement(t, ctx, below, `select 1 from `+name+` for key share`)
				err, free := awaitBlockedBy(t, database, changingPID, belowPID, locked)
				if free != change.free {
					t.Errorf("%s: a row below finds its source free: %t, want %t", change.name, free, change.free)
				}
				if ended := changing.Rollback(ctx); ended != nil {
					t.Fatal(ended)
				}
				if !free {
					err = testwait.Receive(t, "the lock of a row below after the change is undone", locked)
				}
				if err != nil {
					t.Fatalf("%s: %v", change.name, err)
				}
				if err := below.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	if asked == 0 {
		t.Fatal("no table passes its second projects on")
	}
}

// TestAnEditOfAnOldMessageUnderManyRepliesGoesThrough: the first message of a conversation is an old row, and each of its
// replies answers the one before and has its keys. Its author is a party of all of them, which the fill of messages tells
// each reply. The control passes the author on from reply to reply inside the edit, and exceeds PostgreSQL's stack.
func TestAnEditOfAnOldMessageUnderManyRepliesGoesThrough(t *testing.T) {
	t.Parallel()
	const length = 800
	for _, atOnce := range []bool{false, true} {
		t.Run(map[bool]string{false: "before the fill", true: "first keys passed on at once"}[atOnce], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			if atOnce {
				passFirstKeysOnAtOnce(t, database, "messages")
			}
			plant(t, database, "messages", map[string]any{"id": firstKeysOne, "author": map[string]any{"kind": "user", "id": "dave"}, "body": "message 1",
				"target": "role:reader", "created_at": "2026-01-01T00:01:00Z"})
			changeRow(t, database, `insert into messages (id, author, body, target, created_at, in_reply_to)
				select md5('reply-' || n)::uuid, $1::jsonb, 'message ' || n, 'role:reader', '2026-01-01'::timestamptz + n * interval '1 minute',
					case when n = 2 then $2::uuid else md5('reply-' || n - 1)::uuid end
				from generate_series(2, $3::int) n order by n`, firstKeysCarol, firstKeysOne, length)
			requireFilled(t, database, "messages", length-1)

			_, err := database.Pool.Exec(t.Context(), `update messages set body = 'edited', edited_at = now() where id = $1`, firstKeysOne)
			if atOnce {
				if !ReadSQLState(err).Is(pgerrcode.StatementTooComplex) {
					t.Fatalf("control: the edit ended with %v, want SQLSTATE %s", err, pgerrcode.StatementTooComplex)
				}
				return
			}
			if err != nil {
				t.Fatalf("edit the first message of %d: %v", length, err)
			}
			requireFilled(t, database, "messages", length)
		})
	}
}
