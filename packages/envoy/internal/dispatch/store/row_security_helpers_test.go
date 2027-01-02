package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedContentProjects(t *testing.T, database *Store) {
	t.Helper()
	contentExec(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'alpha control', 'carol'), ('BETA', 'beta control', 'carol'), ('GAMMA', 'gamma control', 'carol'), ('SEEDA', 'seed alpha', 'carol'), ('SEEDB', 'seed beta', 'carol')`)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-1', 'SEEDA', 1, 'catalog source control', '00000000000000000001', '{"kind":"user","id":"carol"}'), ('KEYCASE-2', 'SEEDB', 2, 'other source control', '00000000000000000002', '{"kind":"user","id":"dave"}')`)
}

func contentExec(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("content write affected %d rows: %s (%v)", tag.RowsAffected(), statement, err)
	}
}

func contentWant(t *testing.T, database *Store, statement, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(context.Background(), statement).Scan(&got); err != nil || got != want {
		t.Errorf("%s = %q (%v), want %q", statement, got, err, want)
	}
}

func seedContentTable(t *testing.T, ctx context.Context, conn *pgx.Conn, table *seedTable, overrides func(string) map[string]string) error {
	t.Helper()
	var held int
	if err := conn.QueryRow(ctx, "select count(*) from "+table.name).Scan(&held); err != nil || held > 0 {
		return err
	}
	rows, ok := seedEntryRows(table.name)
	if !ok {
		rows = []map[string]string{nil}
	}
	rows = rows[:1]
	parents := map[string][][]string{}
	for _, key := range table.keys {
		if key.parent != table.name {
			read, err := parentKeys(ctx, conn, key)
			if err != nil {
				return err
			}
			parents[key.name] = read
		}
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if event, owed := contentSeedEvents[table.name]; owed {
			if _, err := tx.Exec(ctx, event); err != nil {
				return fmt.Errorf("seed the event behind %s: %w", table.name, err)
			}
		}
		for i, values := range rows {
			row := maps.Clone(values)
			if row == nil {
				row = map[string]string{}
			}
			maps.Copy(row, overrides(table.name))
			statement, args, err := seedInsert(table, row, i+1, parents)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, statement, args...)
			if err != nil {
				state := ReadSQLState(err)
				if state.Is(pgerrcode.UniqueViolation) {
					return fmt.Errorf("seed duplicate %s: %w", table.name, err)
				}
				return fmt.Errorf("seed %s: %w", table.name, err)
			}
		}
		return facts.Follow(ctx, tx)
	})
}

var contentSeedEvents = map[string]string{
	"comment_thread_follows": `insert into events (issue_key, type, actor, payload, notify, seq)
		select issue_key, 'thread.follower_added', '{"kind":"user","id":"carol"}', jsonb_build_object('comment_id', id, 'session_id', 'catalog-session'), false,
			(select max(seq) + 1 from events) from comments where id = (select id from comments order by id limit 1)`,
}

func (l RowSecurityList) fillStatement(name string) (string, error) {
	rows, err := l.fillRows(name)
	if err != nil {
		return "", err
	}
	return l.keyStatement(name, rows)
}

func openKeyedStore(t *testing.T, materialized ...string) (*Store, RowSecurityList) {
	t.Helper()
	database, classes := openTestStore(t), maps.Clone(RowSecurityClasses)
	facts.LetRowsDiffer(t, database.Pool)
	for _, name := range materialized {
		table, found := classes[name]
		if !found || !table.Keyed() || table.View || table.PartitionOf != "" || !table.Unkeyed || table.Activated || table.Surface == "" {
			t.Fatalf("%s is not an uninstalled keyed fixture table", name)
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	for _, name := range materialized {
		table := classes[name]
		columns := RowSecurityColumns(classes, name)
		if table.HasTargets() {
			columns = append(columns, RowSecurityColumn{Name: "copied_project_keys", Type: "text[]"},
				RowSecurityColumn{Name: "copied_owner_required", Type: "boolean"}, RowSecurityColumn{Name: "copied_parties", Type: "text[]"})
		}
		if table.Writer {
			columns = append(columns, RowSecurityColumn{Name: "writer_project", Type: "text"}, RowSecurityColumn{Name: "writer_person", Type: "text"},
				RowSecurityColumn{Name: "writer_recorded", Type: "boolean"}, RowSecurityColumn{Name: "writer_decides", Type: "boolean"},
				RowSecurityColumn{Name: "writer_project_known", Type: "boolean"}, RowSecurityColumn{Name: "writer_origin", Type: "text"},
				RowSecurityColumn{Name: "recipient_project", Type: "text"})
		}
		if table.Recipient != "" {
			columns = append(columns, RowSecurityColumn{Name: "recipient_person", Type: "text"}, RowSecurityColumn{Name: "recipient_decided", Type: "text"})
		}
		additions := make([]string, len(columns))
		for index, column := range columns {
			additions[index] = "add column if not exists " + pgx.Identifier{column.Name}.Sanitize() + " " + column.Type
		}
		changeRow(t, database, "alter table "+pgx.Identifier{"public", name}.Sanitize()+" "+strings.Join(additions, ", "))
	}
	return database, classes
}

func plant(t *testing.T, database *Store, table string, values map[string]any) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		var defaults string
		if err := tx.QueryRow(ctx, `
			select coalesce(jsonb_object_agg(a.attname, case t.typcategory
				when 'N' then to_jsonb(0) when 'B' then to_jsonb(false) when 'A' then to_jsonb('{}'::text)
				when 'D' then to_jsonb(now()) when 'U' then case t.typname
					when 'uuid' then to_jsonb(gen_random_uuid()) when 'bytea' then to_jsonb(''::text) else '{}'::jsonb end
				else to_jsonb(case when $1 ~ '(_nodes|_tuples|refs)$' then 'invented_x' else 'x' end) end), '{}')::text
			from pg_attribute a join pg_type t on t.oid = a.atttypid
			where a.attrelid = ('public.' || $1)::regclass and a.attnum > 0 and a.attnotnull and not a.atthasdef
				and a.attidentity = '' and not a.attisdropped`, table).Scan(&defaults); err != nil {
			return err
		}
		row := map[string]any{}
		if err := json.Unmarshal([]byte(defaults), &row); err != nil {
			return err
		}
		maps.Copy(row, values)
		columns := slices.Sorted(maps.Keys(row))
		encoded, err := json.Marshal(row)
		if err != nil {
			return err
		}
		list := strings.Join(columns, ", ")
		_, err = tx.Exec(ctx, `insert into public.`+table+` (`+list+`) select `+list+` from jsonb_populate_record(null::public.`+table+`, $1::jsonb)`, encoded)
		return err
	})
	if err != nil {
		t.Fatalf("store a row of %s: %v", table, err)
	}
}

func belongings(t *testing.T, database *Store, classes RowSecurityList, table, where string) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(context.Background(), `select array_to_string(array[`+strings.Join(textColumns(classes.KeyColumns(table)), ", ")+`], ' ', '-')
		from public.`+table+` where `+where).Scan(&held); err != nil {
		t.Fatalf("read the row of %s where %s: %v", table, where, err)
	}
	return held
}

func textColumns(columns []string) []string {
	texts := make([]string, len(columns))
	for index, column := range columns {
		texts[index] = column + "::text"
	}
	return texts
}

func wantBelongings(t *testing.T, database *Store, classes RowSecurityList, want map[string]string) {
	t.Helper()
	for _, row := range slices.Sorted(maps.Keys(want)) {
		table, where, _ := strings.Cut(row, " where ")
		if held := belongings(t, database, classes, table, where); held != want[row] {
			t.Errorf("%s belongs to %q, want %q", row, held, want[row])
		}
	}
}

func keyRows(t *testing.T, database *Store, classes RowSecurityList, tables ...string) {
	t.Helper()
	fills := make([]keyFill, len(tables))
	for index, table := range tables {
		fills[index] = keyFill{table: table}
	}
	if err := database.fillKeys(context.Background(), discardLog, classes, fills); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
}

func changeRow(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	var err error
	if class := statementClasses.of(statement); class.runsBlock || class.control != "" {
		err = runScript(context.Background(), database, statement)
	} else {
		_, err = database.Pool.Exec(context.Background(), statement, args...)
	}
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// messagesAlone stops what the bridge and the search do with a message, for a test of the keys of the message tables
// themselves: some name a person or a role on no issue, of which no server makes a message and no comment can be made.
func messagesAlone(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `alter table messages disable trigger write_comment_of_message;
		alter table post_body_history disable trigger write_comment_history_of_message;
		alter table item_person_mentions disable trigger write_comment_person_of_message;
		alter table message_deliveries disable trigger write_comment_attempt_of_message;
		alter table user_agent_thread_dismissed disable trigger write_comment_dismissal_of_message;
		alter table message_send_request_keys disable trigger write_comment_send_key_of_message;
		alter table going_request_posts disable trigger write_comment_source_of_message;
		alter table ask_rewrites disable trigger name_question_comment_of_message;
		alter table search_items disable trigger search_items_no_message`)
}

func beginKeyFills(t *testing.T, database *Store) {
	t.Helper()
	tables := []string{"message_deliveries", "comment_deliveries"}
	for name, class := range RowSecurityClasses {
		if class.Writer && class.Leaving == "" {
			tables = append(tables, name)
		}
	}
	changeRow(t, database, `insert into key_fills (table_name, started_at) select unnest($1::text[]), now()`, tables)
}

var firstKeysPassedOnlyToStartedFills = regexp.MustCompile(`(?m)^  if [^\n]* then\n    started := [^\n]*\n    if not [^\n]*\n  end if;\n`)

func passFirstKeysOnAtOnce(t *testing.T, database *Store, table string) {
	t.Helper()
	var installed string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(('public.' || $1 || '_row_security_propagate()')::regprocedure)`, table).Scan(&installed); err != nil {
		t.Fatal(err)
	}
	atOnce := firstKeysPassedOnlyToStartedFills.ReplaceAllString(installed, "")
	if atOnce == installed || strings.Contains(atOnce, "started :=") {
		t.Fatalf("the installed propagation of %s holds no single condition on the fills that have begun", table)
	}
	changeRow(t, database, atOnce)
}

func requireFilled(t *testing.T, database *Store, table string, want int) {
	t.Helper()
	var filled int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where not (`+RowSecurityClasses.unfilledRow(table, "t")+`)) from `+table+` t`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != want {
		t.Fatalf("%d rows of %s have their keys, want %d", filled, table, want)
	}
}

func plantReplyToAnOldMessage(t *testing.T, database *Store, beside func()) {
	t.Helper()
	plant(t, database, "messages", map[string]any{"id": firstKeysOne, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "an old question",
		"created_at": "2026-01-01T00:01:00Z"})
	changeRow(t, database, `insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_quote)
		values ($1, 'KEYCASE-1', $2::jsonb, 'a reply', 'session:reader', $3, 'old question')`, firstKeysTwo, firstKeysCarol, firstKeysOne)
	beside()
	changeRow(t, database, `update messages set body = 'an old question, edited', edited_at = now() where id = $1`, firstKeysOne)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from messages t where id = $1`, firstKeysTwo),
		`{"project_key":"SEEDA", "target_project_keys":null}`)
}

type firstKeysStatement struct {
	sql  string
	args []any
}

type firstKeysPair struct {
	name, table string
	onTheWay    []string
	plant       func(*testing.T, *Store)
	filled      int
	rows        int
	change      firstKeysStatement
	changeNext  firstKeysStatement
	otherHolds  firstKeysStatement
	otherWrites firstKeysStatement
}

func firstKeysPairs() []firstKeysPair {
	question := func(id string) firstKeysStatement {
		return firstKeysStatement{`update asks set question = 'A reworded question?', edited_at = now() where id = $1`, []any{id}}
	}
	return []firstKeysPair{
		{
			name: "the deletion of a comment and the relay of its delivery", table: "comments", rows: 1,
			plant: func(t *testing.T, database *Store) {
				plant(t, database, "comments", map[string]any{"id": firstKeysOne, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "an old comment"})
				plant(t, database, "comment_deliveries", map[string]any{"comment_id": firstKeysOne, "target": "session:reader", "attempt": 1, "delivery": "btw", "state": "pending"})
			},
			otherHolds: firstKeysStatement{`select 1 from comment_deliveries where comment_id = $1 and attempt = 1 for update`, []any{firstKeysOne}},
			change: firstKeysStatement{`update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = $2 where id = $1`,
				[]any{firstKeysOne, firstKeysCarol}},
			otherWrites: firstKeysStatement{`update comment_deliveries set claimed_at = now() where comment_id = $1 and attempt = 1 and state = 'pending'`, []any{firstKeysOne}},
			changeNext:  firstKeysStatement{`update comment_deliveries set state = 'failed', error = 'deleted', claimed_at = now() where comment_id = $1 and state = 'pending'`, []any{firstKeysOne}},
		},
		{
			name: "a document that settles two questions and the search worker that indexes them", table: "asks", rows: 2,
			plant: func(t *testing.T, database *Store) {
				for _, id := range []string{firstKeysOne, firstKeysTwo} {
					plant(t, database, "asks", map[string]any{"id": id, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "question": "An old question?", "state": "open"})
				}
			},
			change: question(firstKeysOne),
			otherWrites: firstKeysStatement{upsertSearchItemsQuery, []any{
				[]string{"ask", "ask"}, []string{firstKeysTwo, firstKeysOne}, []string{"SEEDA", "SEEDA"}, []string{"KEYCASE-1", "KEYCASE-1"},
				[]string{firstKeysCarol, firstKeysCarol}, []time.Time{time.Unix(0, 0), time.Unix(0, 0)}, []string{"ask", "ask"},
				[]string{firstKeysTwo, firstKeysOne}, []string{"", ""}, []string{"An old question?", "An old question?"}, []string{"", ""},
			}},
			changeNext: question(firstKeysTwo),
		},
		{
			name: replyDeletionPair, table: "messages", filled: 1, rows: 2,
			plant: func(t *testing.T, database *Store) {
				plantReplyToAnOldMessage(t, database, func() {
					changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', 'reader', 'pending')`, firstKeysTwo)
				})
			},
			otherHolds: firstKeysStatement{`select 1 from message_deliveries where message_id = $1 and attempt = 1 for update`, []any{firstKeysTwo}},
			change: firstKeysStatement{`update messages set body = '', deleted_at = now(), deleted_by = $2 where id = $1`,
				[]any{firstKeysTwo, firstKeysCarol}},
			otherWrites: firstKeysStatement{`update message_deliveries set claimed_at = now() where message_id = $1 and attempt = 1`, []any{firstKeysTwo}},
			changeNext:  firstKeysStatement{`update message_deliveries set state = 'failed', error = 'deleted', claimed_at = now() where message_id = $1 and state = 'pending'`, []any{firstKeysTwo}},
		},
		{
			name: replyFramePair, table: "messages", onTheWay: []string{"going_request_posts", "going_request_sources"}, filled: 1, rows: 2,
			plant: func(t *testing.T, database *Store) {
				plantReplyToAnOldMessage(t, database, func() {
					facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at) values ($1, $2::jsonb, 'SEEDA', 'question', now() + interval '1 hour')`, firstKeysThree, firstKeysCarol)
					changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'message', $2)`, firstKeysThree, firstKeysTwo)
					changeRow(t, database, `insert into going_request_posts (request_id, message_id) values ($1, $2)`, firstKeysThree, firstKeysTwo)
				})
			},
			change:      firstKeysStatement{`select 1 from going_requests where id = $1 for key share`, []any{firstKeysThree}},
			otherWrites: firstKeysStatement{`update messages set body = 'a reply, edited', edited_at = now() where id = $1`, []any{firstKeysTwo}},
			changeNext: firstKeysStatement{`insert into going_events (request_id, sequence, name, data) values ($1, 1, 'item', jsonb_build_object('kind', 'message', 'id', $2::text))`,
				[]any{firstKeysThree, firstKeysTwo}},
		},
	}
}

func (pair firstKeysPair) meet(t *testing.T, ctx context.Context, database *Store) (requestErr, otherErr error) {
	t.Helper()
	other, otherPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if pair.otherHolds.sql != "" {
		if _, err := other.Exec(ctx, pair.otherHolds.sql, pair.otherHolds.args...); err != nil {
			t.Fatal(err)
		}
	}
	request, requestPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := request.Exec(ctx, pair.change.sql, pair.change.args...); err != nil {
		t.Fatal(err)
	}
	end := func(tx pgx.Tx, err error) error {
		if err != nil {
			_ = tx.Rollback(context.Background())
			return err
		}
		return tx.Commit(ctx)
	}
	written := startRowSecurityStatement(t, ctx, other, pair.otherWrites.sql, pair.otherWrites.args...)
	otherErr, free := awaitBlockedBy(t, database, requestPID, otherPID, written)
	if free {
		otherErr = end(other, otherErr)
	}
	_, requestErr = request.Exec(ctx, pair.changeNext.sql, pair.changeNext.args...)
	requestErr = end(request, requestErr)
	if !free {
		otherErr = end(other, testwait.Receive(t, "the other writer after the request ends", written))
	}
	return requestErr, otherErr
}

const (
	firstKeysCarol = `{"kind":"user","id":"carol"}`
	firstKeysOne   = "95000000-0000-4000-8000-000000000001"
	firstKeysTwo   = "95000000-0000-4000-8000-000000000002"
	firstKeysThree = "95000000-0000-4000-8000-000000000003"
)

const (
	replyDeletionPair = "the deletion of a reply and the relay of its delivery"
	replyFramePair    = "a frame that shows a reply and the edit of that reply"
)

const lostItem = "6e000000-0000-4000-8000-00000000000f"

type rowSecurityKeyCase struct {
	Name                 string
	Tables               []string
	Seed, Move, WriteOld func(*testing.T, *Store)
	Verify               func(*testing.T, *Store, string)

	MoveNotApplicable     string
	WriteOldNotApplicable string
	MoveUnchanged         map[string]string
}

var rowSecurityKeyCaseProviders = map[string]func(*testing.T, *Store) []rowSecurityKeyCase{}

func registerRowSecurityKeyCases(surface string, provider func(*testing.T, *Store) []rowSecurityKeyCase) {
	if surface == "" || provider == nil || rowSecurityKeyCaseProviders[surface] != nil {
		panic("row security key cases require a distinct surface and a provider")
	}
	rowSecurityKeyCaseProviders[surface] = provider
}

func countRowSecurityRows(t *testing.T, database *Store, table, where string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()+" t where "+where).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %s: %v", table, err)
	}
	return rows
}

type catalogRelation struct {
	Name        string
	View        bool
	PartitionOf string
	Columns     []string
}

func (relation catalogRelation) holdsRows() bool {
	return relation.Name != "" && !relation.View && relation.PartitionOf == ""
}

func readCatalogRelations(t *testing.T, database *Store) map[string]catalogRelation {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select case when n.nspname = 'public' then '' else n.nspname || '.' end || c.relname, c.relkind in ('v', 'm'), coalesce(parent.relname, ''),
			array(select a.attname::text from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped)
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_inherits i on i.inhrelid = c.oid and c.relispartition
		left join pg_class parent on parent.oid = i.inhparent
		where n.nspname <> 'information_schema' and n.nspname !~ '^pg_' and c.relkind in ('r', 'p', 'v', 'm', 'f')
			and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`)
	if err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogRelation])
	if err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	catalog := make(map[string]catalogRelation, len(relations))
	for _, relation := range relations {
		catalog[relation.Name] = relation
	}
	return catalog
}

func sessionTupleMarked(t *testing.T, database *Store, session string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(t.Context(), "select "+SessionTuplesMarkedSQL("$1"), session).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	return marked
}

// SessionTuplesMarkedSQL is a boolean expression that looks up sessionExpr in the mark's primary key.
// Only the owner may read it; sessionExpr must be trusted SQL, not a session identifier's value.
func SessionTuplesMarkedSQL(sessionExpr string) string {
	return "exists (select from public.session_tuple_marks session_tuple_mark where session_tuple_mark.session_id = (" + sessionExpr + ")::text)"
}

func (s *Store) StepSessionTuples(ctx context.Context, session string) (SessionTuplesState, error) {
	return s.stepSessionTuples(ctx, session, "")
}

func beginRowSecurityTransaction(t *testing.T, ctx context.Context, database *Store, options pgx.TxOptions) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, options)
	if err != nil {
		t.Fatalf("begin a row-security transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx, BackendPID(tx)
}

func startRowSecurityStatement(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, args ...any) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan error, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		_, err := tx.Exec(ctx, statement, args...)
		answered <- err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the row-security statement worker to return before transaction cleanup", joined)
	})
	return answered
}

func requireRowSecurityFields(t *testing.T, row pgx.Row, expected string) {
	t.Helper()
	var got, want map[string]any
	if err := row.Scan(&got); err != nil {
		t.Fatalf("read the stored row's protection: %v", err)
	}
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatalf("decode the expected protection: %v", err)
	}
	for column, value := range want {
		if held, found := got[column]; !found || !reflect.DeepEqual(held, value) {
			t.Errorf("stored %s = %#v (present %t), want %#v", column, held, found, value)
		}
	}
}
