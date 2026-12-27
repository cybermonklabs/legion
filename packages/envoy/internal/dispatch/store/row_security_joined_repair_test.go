package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	graphStageVersion = 20261225204641

	joinedSummary = "a8100000-0000-4000-8000-000000000001"
	joinedQuote   = "a8100000-0000-4000-8000-000000000002"
	joinedComment = "a8100000-0000-4000-8000-000000000003"
)

// joinedRepairRows are rows whose keys the graph stage completes, each with the targets and the reader that it holds once
// every source of the joined registry restricts it. MOVED comes from a source that is deleted before the upgrade, SOURCE
// and carol from sources that the graph stage's stamps do not know.
var joinedRepairRows = []struct{ name, table, where, want string }{
	{"summary", "messages", "t.id = '" + joinedSummary + "'", "HOME,SOURCE carol"},
	{"quote", "messages", "t.id = '" + joinedQuote + "'", "HOME,SOURCE carol"},
	{"delivery", "message_deliveries", "t.message_id = '" + joinedSummary + "' and t.attempt = 2", "HOME,SOURCE carol"},
	{"event", "events", "t.type = 'message.delivery'", "HOME,MOVED,SOURCE carol"},
	{"reference", "refs", "t.from_kind = 'message' and t.from_id = '" + joinedSummary + "'", "MOVED carol"},
	{"suggestion", "write_suggestions", "t.suggested_id = 'joined-node'", "SOURCE"},
}

func openUpgradedJoinedRows(t *testing.T) *Store {
	t.Helper()
	database := openMigratedTestStore(t, graphStageVersion)
	source := seedLiveNote(t, database)
	plant(t, database, "issues", map[string]any{"key": "MOVED-1", "project_key": "MOVED"})
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'undelivered notices')`, joinedSummary)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $1, posted_at = now() where event_id = $2`, joinedSummary, source)
	changeRow(t, database, `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
		values ($1, 'HOME-1', '{"kind":"user","id":"carol"}', 'an answer', $2, 'undelivered')`, joinedQuote, joinedSummary)
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, error_author)
		values ($1, 1, 'btw', 'recipient', 'failed', 'refused', '{"kind":"user","id":"dave","project":"MOVED"}')`, joinedSummary)
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 2, 'btw', 'recipient', 'sent')`, joinedSummary)
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', 'message.delivery', '{"kind":"system","id":"dispatch"}', jsonb_build_object('message_id', $1::text, 'attempt', 1), false, 2)`, joinedSummary)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'MOVED-1', '{"kind":"user","id":"dave"}', 'named by the summary')`, joinedComment)
	changeRow(t, database, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'comment', $2)`, joinedSummary, joinedComment)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
		values ('note', 'joined-node', 'note', 'project', 'live', 'SOURCE', now(), '{"kind":"user","id":"carol"}', 0)`)
	changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
		values ('issue', 'HOME-1', 'session', 'writer', 'related', 1, 'note', 'joined-node')`)
	changeRow(t, database, `delete from message_deliveries where message_id = $1 and attempt = 1`, joinedSummary)
	changeRow(t, database, `delete from comments where id = $1`, joinedComment)
	first, _ := graphStageRegistry()
	for _, fill := range rowSecurityOrdinaryKeyFills() {
		if fill.progress == "" && first[fill.table].installed() {
			changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) values ($1, now(), now())
				on conflict (table_name) do update set started_at = excluded.started_at, done_at = excluded.done_at`, fill.table)
		}
	}
	migrateAbove(t, database, graphStageVersion, latestVersion)
	for _, row := range joinedRepairRows {
		var unfilled bool
		if err := database.Pool.QueryRow(t.Context(), "select "+RowSecurityClasses.unfilledRow(row.table, "t")+" from "+row.table+" t where "+row.where).Scan(&unfilled); err != nil {
			t.Fatalf("read the %s after the upgrade: %v", row.name, err)
		}
		if unfilled {
			t.Fatalf("the %s waits for its keys, so the ordinary fill selects it", row.name)
		}
	}
	return database
}

func isJoinedFill(fill keyFill) bool {
	return strings.HasSuffix(fill.progress, joinedRetentionSuffix) || strings.HasSuffix(fill.progress, joinedSourceRepairSuffix)
}

func TestTheJoinedRepairRestrictsCompleteRowsAndKeepsDeletedSources(t *testing.T) {
	t.Parallel()
	var every []string
	for _, row := range joinedRepairRows {
		every = append(every, row.name)
	}
	for _, test := range []struct {
		name string
		fill func(context.Context, *Store) error
		open []string
	}{
		{"no repair", func(context.Context, *Store) error { return nil }, every},
		{"the ordinary fills in its place", func(ctx context.Context, database *Store) error {
			fills := rowSecurityOrdinaryKeyFills()
			for index, fill := range fills {
				fills[index].progress = "again_" + cmp.Or(fill.progress, fill.table)
			}
			return database.fillKeys(ctx, discardLog, RowSecurityClasses, fills)
		}, every},
		{"every fill but the joined ones", func(ctx context.Context, database *Store) error {
			return database.fillKeys(ctx, discardLog, RowSecurityClasses, slices.DeleteFunc(rowSecurityKeyFills(), isJoinedFill))
		}, []string{"reference", "suggestion"}},
		{"every fill", func(ctx context.Context, database *Store) error { return database.FillKeys(ctx, discardLog) }, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openUpgradedJoinedRows(t)
			if err := test.fill(t.Context(), database); err != nil {
				t.Fatal(err)
			}
			var open []string
			for _, row := range joinedRepairRows {
				var held string
				if err := database.Pool.QueryRow(t.Context(), "select concat_ws(' ', array_to_string(t.target_project_keys, ','), t.reader_person) from "+
					row.table+" t where "+row.where).Scan(&held); err != nil {
					t.Fatalf("read the %s: %v", row.name, err)
				}
				if held != row.want {
					t.Logf("the %s holds %q of %q", row.name, held, row.want)
					open = append(open, row.name)
				}
			}
			if !slices.Equal(open, test.open) {
				t.Errorf("rows without their full restriction = %v, want %v", open, test.open)
			}
			if done, err := database.KeyFillsDone(t.Context()); err != nil || done != (len(test.open) == 0) {
				t.Errorf("key fills done = %t (%v), want %t", done, err, len(test.open) == 0)
			}
			if len(test.open) != 0 {
				return
			}
			for _, fill := range rowSecurityKeyFills() {
				if !isJoinedFill(fill) {
					continue
				}
				fill.progress = "settled_" + fill.progress
				if err := database.fillTable(t.Context(), discardLog, RowSecurityClasses, fill); err != nil {
					t.Fatal(err)
				}
				if record := readKeyFill(t, database, fill.progress); !record.done || record.filled != 0 {
					t.Errorf("%s over repaired rows records %+v, want done with no row", fill.progress, record)
				}
			}
		})
	}
}

func joinedFill(t *testing.T, progress string) keyFill {
	t.Helper()
	fills := rowSecurityKeyFills()
	at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.progress == progress })
	if at < 0 {
		t.Fatalf("the key fill schedule lacks %s", progress)
	}
	return fills[at]
}

func seedJoinedSummary(t *testing.T, database *Store) {
	t.Helper()
	source := seedLiveNote(t, database)
	changeRow(t, database, `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'undelivered notices', 'reviewer', array[$2::bigint])`, joinedSummary, source)
}

func TestTheJoinedRepairReachesLiveAndReaderOnlyRows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedJoinedSummary(t, database)
	changeRow(t, database, `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ($1::uuid, 'joined', 'message/' || $1::text || '#joined', 0, 'paragraph', 'joined', 'summary', now(), now())`, joinedSummary)
	changeRow(t, database, `insert into user_threads (login, thread_id, kind, project_key, read_through) values ('carol', $1::uuid, 'message', 'HOME', now())`, joinedSummary)
	changeRow(t, database, `alter table message_blocks disable trigger user;
		update message_blocks set target_project_keys = '{MOVED}', target_owner_required = false, target_parties = '{}',
			copied_project_keys = '{}', copied_owner_required = false, copied_parties = '{}', copied_reader_people = '{}', reader_person = null;
		alter table message_blocks enable trigger user;
		alter table user_threads disable trigger user;
		update user_threads set copied_reader_people = '{}', reader_person = 'dave';
		alter table user_threads enable trigger user`)
	for _, table := range []string{"message_blocks", "user_threads"} {
		if err := database.fillTable(t.Context(), discardLog, RowSecurityClasses, joinedFill(t, table+joinedSourceRepairSuffix)); err != nil {
			t.Fatal(err)
		}
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from message_blocks t where t.message_id = $1`, joinedSummary),
		`{"project_key":"HOME","target_project_keys":["HOME","MOVED","SOURCE"],"copied_project_keys":["MOVED"],"reader_person":"carol"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from user_threads t where t.thread_id = $1`, joinedSummary),
		`{"subject_project":"HOME","copied_reader_people":["dave"],"reader_person":""}`)
}

func TestAnInterruptedJoinedRepairResumesAfterItsCommittedBatch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedJoinedSummary(t, database)
	changeRow(t, database, `alter table messages disable trigger user;
		update messages set copied_project_keys = '{}', copied_owner_required = false, copied_parties = '{}', copied_reader_people = '{}',
			target_project_keys = '{}', target_owner_required = false, target_parties = '{}', reader_person = null;
		alter table messages enable trigger user`)
	fill := joinedFill(t, "messages"+joinedSourceRepairSuffix)
	stopped := errors.New("stop after the first committed repair")
	fill.around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		if err == nil && readKeyFill(t, database, fill.progress).filled != 0 {
			return false, stopped
		}
		return done, err
	}
	if err := database.fillTable(t.Context(), discardLog, RowSecurityClasses, fill); !errors.Is(err, stopped) {
		t.Fatalf("the interrupted repair ends with %v, want %v", err, stopped)
	}
	if record := readKeyFill(t, database, fill.progress); record.done || record.filled != 1 {
		t.Fatalf("the interrupted repair records %+v, want one row and not done", record)
	}
	var written string
	if err := database.Pool.QueryRow(t.Context(), `select ctid::text || ' ' || xmin::text from messages where id = $1`, joinedSummary).Scan(&written); err != nil {
		t.Fatal(err)
	}
	fill.around = nil
	if err := database.fillTable(t.Context(), discardLog, RowSecurityClasses, fill); err != nil {
		t.Fatal(err)
	}
	if record := readKeyFill(t, database, fill.progress); !record.done || record.filled != 1 {
		t.Errorf("the resumed repair records %+v, want done with the one row", record)
	}
	var resumed string
	if err := database.Pool.QueryRow(t.Context(), `select ctid::text || ' ' || xmin::text from messages where id = $1`, joinedSummary).Scan(&resumed); err != nil || resumed != written {
		t.Errorf("the resumed repair writes the row again: %s after %s (%v)", resumed, written, err)
	}
}

func TestTheJoinedFillsKeepRestrictionsBeforeAnySourceWidens(t *testing.T) {
	t.Parallel()
	place := map[string]int{}
	for index, fill := range rowSecurityKeyFills() {
		place[cmp.Or(fill.progress, fill.table)] = index
	}
	for _, order := range [][2]string{
		{"graph_tuples" + joinedRetentionSuffix, "graph_nodes" + joinedRetentionSuffix},
		{"refs" + joinedRetentionSuffix, "graph_nodes" + joinedRetentionSuffix},
		{"graph_nodes" + joinedRetentionSuffix, "outbox_role_undelivered_notes_copies"},
		{"write_suggestions" + joinedRetentionSuffix, "outbox_role_undelivered_notes_copies"},
		{"events_undelivered_copies", "outbox_role_undelivered_notes" + joinedSourceRepairSuffix},
		{"outbox_role_undelivered_notes" + joinedSourceRepairSuffix, "messages" + joinedSourceRepairSuffix},
		{"messages" + joinedSourceRepairSuffix, "events" + joinedSourceRepairSuffix},
		{"graph_nodes" + joinedSourceRepairSuffix, "write_suggestions" + joinedSourceRepairSuffix},
	} {
		before, found := place[order[0]]
		after, follows := place[order[1]]
		if !found || !follows || before >= after {
			t.Errorf("%s runs at %d (%t) and %s at %d (%t), want the first before the second", order[0], before, found, order[1], after, follows)
		}
	}
	for _, copied := range []string{"messages", "message_deliveries", "events"} {
		if _, found := place[copied+joinedRetentionSuffix]; found {
			t.Errorf("%s follows no repaired row, so its own repair keeps what it holds", copied)
		}
	}
}
