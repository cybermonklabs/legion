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
	joinedPlan    = "a8100000-0000-4000-8000-000000000003"
)

// joinedRepairRows are rows that a server of the release before writes between the content stages and the joined one, each
// with the targets that it holds once every source of the joined registry restricts it. MOVED comes from a source that is
// gone before the upgrade, SOURCE from one that the stamps of the content stages do not know. The table of the reference
// has columns and no stamp by then: no database has that stage's stamps, so its row waits for the ordinary fill.
var joinedRepairRows = []struct {
	name, table, where, want string
	unfilled                 bool
}{
	{"summary", "messages", "t.id = '" + joinedSummary + "'", "HOME,SOURCE", false},
	{"quote", "messages", "t.id = '" + joinedQuote + "'", "HOME,SOURCE", false},
	{"delivery", "message_deliveries", "t.message_id = '" + joinedSummary + "' and t.attempt = 2", "HOME,SOURCE", false},
	{"block", "message_blocks", "t.message_id = '" + joinedSummary + "'", "HOME,MOVED,SOURCE", false},
	{"event", "events", "t.type = 'message.delivery'", "HOME,MOVED,SOURCE", false},
	{"reference", "refs", "t.from_kind = 'message' and t.from_id = '" + joinedSummary + "'", "HOME,MOVED,SOURCE", true},
	{"suggestion", "write_suggestions", "t.suggested_id = 'joined-node'", "SOURCE", false},
}

func openUpgradedJoinedRows(t *testing.T) *Store {
	t.Helper()
	database := openMigratedTestStore(t, graphStageVersion)
	source := seedLiveNote(t, database)
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch-outbox"}', 'undelivered notices')`, joinedSummary)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $1, posted_at = now() where event_id = $2`, joinedSummary, source)
	changeRow(t, database, `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
		values ($1, 'HOME-1', '{"kind":"user","id":"carol"}', 'an answer', $2, 'undelivered')`, joinedQuote, joinedSummary)
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 2, 'btw', 'recipient', 'sent')`, joinedSummary)
	changeRow(t, database, `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ($1::uuid, 'joined', 'message/' || $1::text || '#joined', 0, 'paragraph', 'joined', 'summary', now(), now())`, joinedSummary)
	changeRow(t, database, `alter table message_blocks disable trigger user;
		update message_blocks set target_project_keys = array_append(target_project_keys, 'MOVED');
		alter table message_blocks enable trigger user`)
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq, copied_project_keys)
		values ('HOME-1', 'message.delivery', '{"kind":"system","id":"dispatch"}', jsonb_build_object('message_id', $1::text, 'attempt', 2), false, 2, '{MOVED}')`, joinedSummary)
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'MOVED', 'plan', 'Plan', 'doc', '{"kind":"user","id":"dave"}')`, joinedPlan)
	changeRow(t, database, `insert into refs (from_kind, from_id, to_kind, to_id) select 'message', $1, 'artifact', ref_key from artifacts where id = $2`,
		joinedSummary, joinedPlan)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
		values ('note', 'joined-node', 'note', 'project', 'live', 'SOURCE', now(), '{"kind":"user","id":"carol"}', 0)`)
	changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
		values ('issue', 'HOME-1', 'session', 'writer', 'related', 1, 'note', 'joined-node')`)
	// The fill of the release before ended short of the suggestions, which come after the nodes. A node that gets its keys
	// restamps the suggestions that name it only once their own fill has begun.
	const unreached = "write_suggestions"
	first := contentSQLRegistry()
	for _, fill := range RowSecurityClasses.keyFills() {
		if fill.progress == "" && fill.table != unreached && first[fill.table].installed() {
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
		if unfilled != row.unfilled {
			t.Fatalf("the %s waits for its keys = %t, and the ordinary fill selects just such a row, want %t", row.name, unfilled, row.unfilled)
		}
	}
	return database
}

func isJoinedFill(fill keyFill) bool {
	return strings.HasSuffix(fill.progress, joinedRetentionSuffix) || strings.HasSuffix(fill.progress, joinedSourceRepairSuffix)
}

func TestTheJoinedRepairRestrictsCompleteRowsAndKeepsDeletedSources(t *testing.T) {
	t.Parallel()
	var written []string
	for _, row := range joinedRepairRows {
		written = append(written, row.name)
	}
	for _, test := range []struct {
		name string
		fill func(context.Context, *Store) error
		open []string
	}{
		{"no fill", func(context.Context, *Store) error { return nil }, written},
		{"the ordinary fills in its place", func(ctx context.Context, database *Store) error {
			fills := RowSecurityClasses.keyFills()
			for index, fill := range fills {
				fills[index].progress = "again_" + cmp.Or(fill.progress, fill.table)
			}
			return database.fillKeys(ctx, discardLog, RowSecurityClasses, fills)
		}, written},
		{"every fill but the joined ones", func(ctx context.Context, database *Store) error {
			return database.fillKeys(ctx, discardLog, RowSecurityClasses, slices.DeleteFunc(rowSecurityKeyFills(), isJoinedFill))
		}, []string{"block", "suggestion"}},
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
				if err := database.Pool.QueryRow(t.Context(), "select coalesce(array_to_string(t.target_project_keys, ','), '') from "+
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
			requireFillsDone := func(when string, want bool) {
				t.Helper()
				if done, err := database.KeyFillsDone(t.Context()); err != nil || done != want {
					t.Errorf("%s, key fills done = %t (%v), want %t", when, done, err, want)
				}
			}
			requireFillsDone("under the pause that the migration sets over stored rows", false)
			changeRow(t, database, `update key_fill_control set paused = false`)
			requireFillsDone("once the operator ends the pause", len(test.open) == 0)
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

func TestTheJoinedRepairReachesLiveRows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedJoinedSummary(t, database)
	changeRow(t, database, `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ($1::uuid, 'joined', 'message/' || $1::text || '#joined', 0, 'paragraph', 'joined', 'summary', now(), now())`, joinedSummary)
	changeRow(t, database, `alter table message_blocks disable trigger user;
		update message_blocks set target_project_keys = '{MOVED}', target_owner_required = false, target_parties = '{}',
			copied_project_keys = '{}', copied_owner_required = false, copied_parties = '{}';
		alter table message_blocks enable trigger user`)
	if err := database.fillTable(t.Context(), discardLog, RowSecurityClasses, joinedFill(t, "message_blocks"+joinedSourceRepairSuffix)); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from message_blocks t where t.message_id = $1`, joinedSummary),
		`{"project_key":"HOME","target_project_keys":["HOME","MOVED","SOURCE"],"copied_project_keys":["MOVED"]}`)
}

func TestAnInterruptedJoinedRepairResumesAfterItsCommittedBatch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedJoinedSummary(t, database)
	changeRow(t, database, `alter table messages disable trigger user;
		update messages set copied_project_keys = '{}', copied_owner_required = false, copied_parties = '{}',
			target_project_keys = '{}', target_owner_required = false, target_parties = '{}';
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
		if (isJoinedFill(fill) || strings.HasSuffix(fill.progress, "_undelivered_copies")) && !fill.last {
			t.Errorf("%s does not wait while a table is left out", fill.progress)
		}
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
