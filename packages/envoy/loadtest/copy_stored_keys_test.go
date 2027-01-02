package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writeSessionKeysSource writes the source of the resume tests, and has one of its sessions upload a file
// and send one event. That event is the one that titled the session, and it holds the error of a delivery.
// So the server's fill names the session in each kind of column that can name one: owner, writer_actor and
// error_author. The other session's one event names its project, and the fill places that session there.
func writeSessionKeysSource(t *testing.T, database *store.Store) {
	t.Helper()
	writeResumeCopySource(t, database)
	t.Run("upload the session's file", func(t *testing.T) {
		uploadTextFile(t, newCopyTestServer(t, database), "/api/v1/agents/resume-session-1/artifacts", "weir.sql", "The weir stands.\n")
	})
	if t.Failed() {
		t.FailNow()
	}
	for _, statement := range []string{
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error)
			select id, 9, 'steer', 'resume-session-1', 'failed', 'No active model' from messages order by id limit 1`,
		`insert into events (seq, type, actor, payload, notify, created_at)
			select 900001, 'message.delivery', jsonb_build_object('kind', 'session', 'id', t.session_id, 'origin', jsonb_build_object('session_title', t.title)),
				jsonb_build_object('message_id', d.message_id, 'attempt', d.attempt, 'state', d.state, 'error', d.error), false, t.titled_at
			from session_titles t join message_deliveries d on d.session_id = t.session_id where d.attempt = 9`,
		`insert into events (seq, type, actor, payload, notify, created_at)
			select 900002, 'message.delivery', jsonb_build_object('kind', 'session', 'id', t.session_id, 'project', 'RES', 'origin', jsonb_build_object('session_title', t.title)),
				jsonb_build_object('message_id', d.message_id, 'attempt', 8, 'state', 'sent'), false, t.titled_at
			from session_titles t, message_deliveries d where t.session_id = 'resume-session-2' and d.attempt = 9`,
	} {
		if tag, err := database.Pool.Exec(t.Context(), statement); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v", statement, tag.RowsAffected(), err)
		}
	}
}

func keysText(t *testing.T, database *store.Store, query string) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(t.Context(), query).Scan(&text); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return text
}

func keysExec(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func fillKeysAsTheServer(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.FillKeys(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("the server's fill: %v", err)
	}
	if left := keysText(t, database, `select coalesce(string_agg(table_name, ', '), '') from key_fills where done_at is null`); left != "" {
		t.Fatalf("the server's fill has not ended in %s", left)
	}
}

// keepRowsAside keeps the rows of every table, but for those in which the copy and the fill record their own
// progress. The function that it answers names each stored key that differs now in a row, and a table that
// differs in more. It passes over the columns of besides.
func keepRowsAside(t *testing.T, database *store.Store) func(besides ...string) []string {
	t.Helper()
	meta, err := loadCopyTableMeta(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	tables := slices.DeleteFunc(slices.Sorted(maps.Keys(meta)), func(table string) bool {
		return slices.Contains(copyOwnTables, table) || table == "key_fills" || table == "key_fill_control"
	})
	keysExec(t, database, `drop schema if exists kept cascade`, `create schema kept`)
	for _, table := range tables {
		keysExec(t, database, fmt.Sprintf(`create table kept.%[1]s as table public.%[1]s`, quoteIdent(table)))
	}
	differs := func(table string, without []string) bool {
		t.Helper()
		was := fmt.Sprintf(`select to_jsonb(row_was) - coalesce($1::text[], '{}') from kept.%s row_was`, quoteIdent(table))
		is := fmt.Sprintf(`select to_jsonb(row_is) - coalesce($1::text[], '{}') from public.%s row_is`, quoteIdent(table))
		var found bool
		if err := database.Pool.QueryRow(t.Context(), fmt.Sprintf(`select exists ((%[1]s except all %[2]s) union all (%[2]s except all %[1]s))`, was, is), without).Scan(&found); err != nil {
			t.Fatalf("compare the rows of %s: %v", table, err)
		}
		return found
	}
	return func(besides ...string) []string {
		t.Helper()
		var changed []string
		for _, table := range tables {
			var passed []string
			for _, column := range besides {
				if of, name, _ := strings.Cut(column, "."); of == table {
					passed = append(passed, name)
				}
			}
			if !differs(table, passed) {
				continue
			}
			keys := copyEmptyOf(table)
			if differs(table, slices.Concat(passed, keys)) {
				changed = append(changed, table)
			}
			for _, key := range keys {
				others := slices.DeleteFunc(slices.Clone(keys), func(name string) bool { return name == key })
				if differs(table, slices.Concat(passed, others)) {
					changed = append(changed, table+"."+key)
				}
			}
		}
		return changed
	}
}

// TestEachReplicaHoldsTheKeysThatTheServerWouldStore copies a source at multiple 3 with -stored-keys carry and
// then runs the server's own fill on the copy twice over. The fill passes over a row that has a key, a wrong
// one too. So it runs first with its record alone taken away, and finds no row without its keys. Then it runs
// with every key taken away, and stores in each row what the copy did, but for the time at which it first
// saw a session.
func TestEachReplicaHoldsTheKeysThatTheServerWouldStore(t *testing.T) {
	t.Parallel()
	database, ctx := storetest.Open(t), t.Context()
	writeSessionKeysSource(t, database)
	opts := copyOptions{
		CopyID: "keys-carried", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
		OutDir: t.TempDir(), StoredKeys: copyStoredKeysCarry,
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for column, named := range map[string]string{
		"owner":        `owner ~ '^session:' and owner !~ '-r[12]$'`,
		"writer_actor": `writer_actor ->> 'kind' = 'session' and writer_actor ->> 'id' !~ '-r[12]$'`,
		"error_author": `error_author ->> 'kind' = 'session' and error_author ->> 'id' !~ '-r[12]$'`,
	} {
		var counts []string
		for _, table := range slices.Sorted(maps.Keys(meta)) {
			carried := copyRules[table].replicated() && !slices.Contains(copyStampedTables, table)
			if carried && slices.Contains(copyEmptyOf(table), column) && meta[table].column(column).Name != "" {
				counts = append(counts, fmt.Sprintf(`(select count(*) from %s where %s)`, quoteIdent(table), named))
			}
		}
		if len(counts) == 0 || keysText(t, database, `select (`+strings.Join(counts, " + ")+`)::text`) == "0" {
			t.Errorf("no row of the source names a session in %s of a table whose keys the multiply carries, so the test reads nothing there", column)
		}
	}
	if keysText(t, database, `select count(*)::text from session_owners where project_key is not null and session_id !~ '-r[12]$'`) == "0" {
		t.Error("no session of the source belongs to a project, so the test cannot see a row that a replica got before its session")
	}
	if t.Failed() {
		return
	}

	t.Run("the fill finds nothing left to do", func(t *testing.T) {
		keysExec(t, database, `delete from key_fills`)
		changed := keepRowsAside(t, database)
		fillKeysAsTheServer(t, database)
		if after := changed(); len(after) > 0 {
			t.Errorf("the server's fill changed %v in the copy, want nothing", after)
		}
		// The step agent_sessions_projects counts each session that it looks at.
		if filled := keysText(t, database, `select coalesce(string_agg(table_name || ' ' || filled, ', ' order by table_name), '')
			from key_fills where filled <> 0 and table_name <> 'agent_sessions_projects'`); filled != "" {
			t.Errorf("the server's fill counts rows to fill in the copy: %s, want none", filled)
		}
	})
	t.Run("the fill stores the same from nothing", func(t *testing.T) {
		changed := keepRowsAside(t, database)
		colTypes, err := loadColumnTypes(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if err := setKeyTriggers(ctx, database.Pool, false); err != nil {
			t.Fatal(err)
		}
		keysExec(t, database, `delete from agent_sessions`, `delete from key_fills`)
		// emptyStoredKeys leaves out the tables that the scrub truncates, and the multiply has written rows
		// with keys to some of them since.
		for table, columns := range colTypes {
			if err := emptyKeysOf(ctx, database.Pool, table, columns); err != nil {
				t.Fatalf("empty the stored keys of %s: %v", table, err)
			}
		}
		if left, err := copyFilledColumns(ctx, database.Pool, nil); err != nil || len(left) > 0 {
			t.Fatalf("the copy still holds keys in %v (%v), want none before the fill", left, err)
		}
		if err := setKeyTriggers(ctx, database.Pool, true); err != nil {
			t.Fatal(err)
		}
		fillKeysAsTheServer(t, database)
		if after := changed("agent_sessions.first_at"); len(after) > 0 {
			t.Errorf("the server's fill stores other keys than the copy in %v, want the same in each row", after)
		}
	})
}

// TestTheMultiplyKnowsEachStoredKey looks at each column of copyEmptyColumns that the schema holds in a table
// whose replicas the multiply writes. The table's own trigger fills it in a replica, or it can name a session
// and the multiply maps it, or it is one of those that a replica shares with its source: a project, a person
// or a mark. A new key column fails here until somebody says which it is.
func TestTheMultiplyKnowsEachStoredKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	meta, err := loadCopyTableMeta(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	stamps, err := keyTriggerTables(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	shared := slices.Concat(copyEmptyReaders, copyEmptyWriter, []string{
		"project_key", "subject_project", "target_project_key", "suggested_project_key",
		"parties", "subject_parties", "recipient_person", "recipient_decided",
		"source_rule_required", "words_unread",
	})
	stamped, mapped := 0, 0
	for _, table := range slices.Sorted(maps.Keys(meta)) {
		if !copyRules[table].replicated() {
			continue
		}
		for _, column := range copyEmptyOf(table) {
			if meta[table].column(column).Name == "" {
				continue
			}
			switch {
			case slices.Contains(copyStampedTables, table):
				stamped++
				if !slices.Contains(stamps, table) {
					t.Errorf("the multiply leaves %s.%s to the table's own trigger, and the schema holds none", table, column)
				}
			case storedKeyExpr(column, "v") != "v":
				mapped++
			case !slices.Contains(shared, column):
				t.Errorf("a replica takes %s.%s as its source has it, and nothing says that it names no session: map it in storedKeyExpr, or name it here", table, column)
			}
		}
	}
	if stamped == 0 || mapped == 0 {
		t.Errorf("the multiply leaves %d columns to triggers and maps %d, want some of each", stamped, mapped)
	}
}

// TestTheCopyRecordsWhatItDoesWithStoredKeys copies a source with each value of -stored-keys, after a run
// with the other value that ended after the scrub, which uses none. The copy that carries them stops at the
// end of the fill, goes on from there as after a refused try of it, with a step open and the reason in
// key_fill_control, and stops again among the replicas. The record names the value, and a copy that goes on with the
// other among the replicas is refused. A server takes the keys for whole only in the copy that carries
// them. -check-complete accepts each copy, and refuses it once the server's fill stands as the other needs it.
func TestTheCopyRecordsWhatItDoesWithStoredKeys(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		asked, recorded, other string
		amiss                  map[string]string
	}{
		{"", copyStoredKeysEmpty, copyStoredKeysCarry, map[string]string{
			`update key_fill_control set paused = false`: "is not paused",
		}},
		{copyStoredKeysCarry, copyStoredKeysCarry, copyStoredKeysEmpty, map[string]string{
			`update key_fill_control set paused = true`:                         "is paused",
			`update key_fills set done_at = null where table_name = 'comments'`: "has not ended in comments",
			`delete from key_fills`:                                             "has no step",
		}},
	} {
		t.Run("recorded as "+c.recorded, func(t *testing.T) {
			t.Parallel()
			database, ctx := storetest.Open(t), t.Context()
			writeSmallCopySource(t, database, "OPEN", 1)
			opts := copyOptions{
				CopyID: "stored-keys-record", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
				OutDir: t.TempDir(), StoredKeys: c.asked,
			}
			run := func(opts copyOptions) error {
				_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
				return err
			}
			scrubbed := opts
			scrubbed.ScrubOnly, scrubbed.Multiple, scrubbed.StoredKeys = true, 0, c.other
			scrubbed.Probe = ownServerProbe{pgCopyProbe: pgCopyProbe{pool: database.Pool}}
			if err := run(scrubbed); err != nil {
				t.Fatalf("the scrub alone, with the other value: %v", err)
			}
			carries := c.recorded == copyStoredKeysCarry
			if carries {
				keysExec(t, database, `alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> '`+copyStepFillKeys+`')`)
				if err := run(opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
					t.Fatalf("the copy to stop at the end of the fill ended with %v", err)
				}
				keysExec(t, database, `alter table public.loadtest_copy_progress drop constraint loadtest_stop`,
					`update key_fill_control set stopped_because = 'the key fill would change more than keys'`,
					`update key_fills set done_at = null where table_name = 'comments'`)
			}
			stopped := opts
			stopped.StopAfterSteps = 1
			if err := run(stopped); !errors.Is(err, errCopyStopped) {
				t.Fatalf("the copy to stop among the replicas ended with %v", err)
			}
			changed := opts
			changed.StoredKeys = c.other
			if err := run(changed); err == nil || !strings.Contains(err.Error(), "stored_keys") {
				t.Errorf("the copy went on with -stored-keys %s: %v, want a refusal that names stored_keys", c.other, err)
			}
			if err := run(opts); err != nil {
				t.Fatalf("the copy that goes on: %v", err)
			}

			rec, err := readCopyRecordFile(opts.OutDir)
			if err != nil || rec.StoredKeys != c.recorded {
				t.Fatalf("copy.json: %+v, %v, want stored_keys %q", rec, err, c.recorded)
			}
			var rows int64
			var steps []string
			for _, step := range rec.KeyFill {
				rows += step.Rows
				steps = append(steps, step.Step)
			}
			slices.Sort(steps)
			if want := keysText(t, database, `select coalesce(string_agg(table_name, ',' order by table_name collate "C"), '') from key_fills`); strings.Join(steps, ",") != want || (rows > 0) != carries {
				t.Errorf("copy.json's key_fill counts %d rows in the steps %v, want each of the steps %s, and rows: %t", rows, steps, want, carries)
			}
			if done, err := database.KeyFillsDone(ctx); err != nil || done != carries {
				t.Errorf("a server on the copy takes its keys for whole: %t (%v), want %t", done, err, carries)
			}
			if fill := keysText(t, database, `select concat_ws(' ', paused, stopped_because) from key_fill_control`); (fill == "f") != carries || (fill == "t") == carries {
				t.Errorf("the server's fill is left as %q (paused, stopped_because), want no stop and a pause: %t", fill, !carries)
			}
			if keys := keysText(t, database, `select string_agg(distinct coalesce(project_key, 'none'), ',') from comments`); (keys == "OPEN") != carries || (keys == "none") == carries {
				t.Errorf("the copy's comments hold the project keys %s, want them carried: %t", keys, carries)
			}

			if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err != nil {
				t.Errorf("the finished copy: %v", err)
			}
			for change, says := range c.amiss {
				keysExec(t, database, `create schema kept`, `create table kept.fills as table key_fills`, `create table kept.control as table key_fill_control`, change)
				if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err == nil || !strings.Contains(err.Error(), says) {
					t.Errorf("the finished copy after %q: %v, want a refusal that says %q", change, err, says)
				}
				keysExec(t, database, `delete from key_fills`, `insert into key_fills select * from kept.fills`,
					`update key_fill_control set paused = k.paused from kept.control k`, `drop schema kept cascade`)
			}
			if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err != nil {
				t.Errorf("the finished copy with the server's fill as the copy left it: %v", err)
			}
		})
	}
}

// TestTheKeyFillCountsNoWriteOfEmbeddings scrubs a source with the triggers that count the writes of
// embeddings, which a server installs and no migration does, and then has the second part, at multiple 1,
// fill the stored keys. That part stops before the end of the fill is marked, with the triggers still off,
// and goes on. The counts stay as the scrub left them. A trigger that is off is refused in the source before
// anything changes, and in the finished copy.
func TestTheKeyFillCountsNoWriteOfEmbeddings(t *testing.T) {
	t.Parallel()
	database, ctx := storetest.Open(t), t.Context()
	writeSmallCopySource(t, database, "OPEN", 1)
	if _, _, err := store.InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	keysExec(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) select 'issue', key, title, 'h' from issues on conflict (kind, id) do nothing`,
		`insert into embeddings_write_counts (class, n) values ('insert', 41)`)
	opts := copyOptions{
		CopyID: "write-counts", Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
		OutDir: t.TempDir(), StoredKeys: copyStoredKeysCarry,
	}
	run := func(opts copyOptions) error {
		_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
		return err
	}
	const (
		modes    = `select string_agg(tgenabled::text, '' order by tgname) from pg_trigger where tgname like 'embeddings\_write\_counts\_%'`
		counts   = `select string_agg(class || ' ' || n, ', ' order by class, n) from embeddings_write_counts`
		keyless  = `select count(*)::text from embeddings where kind = 'issue' and subject_project is distinct from 'OPEN'`
		off      = `alter table embeddings disable trigger embeddings_write_counts_update`
		on       = `alter table embeddings enable trigger embeddings_write_counts_update`
		offNamed = "embeddings.embeddings_write_counts_update"
	)

	scrub := opts
	scrub.ScrubOnly, scrub.Multiple, scrub.Probe = true, 0, ownServerProbe{pgCopyProbe: pgCopyProbe{pool: database.Pool}}
	keysExec(t, database, off)
	if err := run(scrub); err == nil || !strings.Contains(err.Error(), offNamed) {
		t.Errorf("the scrub of a source with a trigger off: %v, want a refusal that names %s", err, offNamed)
	}
	if steps := keysText(t, database, `select count(*)::text from public.loadtest_copy_progress`); steps != "0" {
		t.Errorf("the refused scrub recorded %s steps, want none", steps)
	}
	keysExec(t, database, on)
	if err := run(scrub); err != nil {
		t.Fatalf("the scrub alone: %v", err)
	}
	if keysText(t, database, keyless) == "0" {
		t.Fatal("no row of embeddings lacks its key after the scrub, so the fill has none to write there")
	}
	held := keysText(t, database, counts)

	keysExec(t, database, `alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> '`+copyStepFillKeys+`')`)
	if err := run(opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		t.Fatalf("the second part to stop at the end of the fill ended with %v", err)
	}
	if now := keysText(t, database, modes); now != "DDD" {
		t.Errorf("the triggers are in the modes %s before the end of the fill is marked, want DDD", now)
	}
	keysExec(t, database, `alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
	if err := run(opts); err != nil {
		t.Fatalf("the second part that goes on: %v", err)
	}
	if now := keysText(t, database, modes); now != "OOO" {
		t.Errorf("the finished copy has the triggers in the modes %s, want OOO", now)
	}
	if left := keysText(t, database, keyless); left != "0" {
		t.Errorf("%s rows of embeddings do not name their issue's project after the fill", left)
	}
	if now := keysText(t, database, counts); now != held {
		t.Errorf("the second part leaves the counts of the writes of embeddings as %s, want %s", now, held)
	}
	if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err != nil {
		t.Errorf("the finished copy: %v", err)
	}
	keysExec(t, database, off)
	if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err == nil || !strings.Contains(err.Error(), offNamed) {
		t.Errorf("the finished copy with a trigger off: %v, want a refusal that names %s", err, offNamed)
	}
}

// TestAFillThatHasNotEndedStaysPaused asks for the end of the scrub's pause while a step of the fill is left,
// after a try of it that was refused.
func TestAFillThatHasNotEndedStaysPaused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keysExec(t, database, `update key_fill_control set paused = true, stopped_because = 'refused'`,
		`insert into key_fills (table_name) values ('comments') on conflict (table_name) do update set done_at = null`)
	if err := openServerKeyFill(t.Context(), database.Pool); err == nil || !strings.Contains(err.Error(), "comments") {
		t.Errorf("the pause ended with %v, want an error that names comments", err)
	}
	if fill := keysText(t, database, `select concat_ws(' ', paused, stopped_because) from key_fill_control`); fill != "t refused" {
		t.Errorf("the server's fill is left as %q (paused, stopped_because), want its pause and its stop while a step has not ended", fill)
	}
}

func TestASchemaWithoutKeyFillsGetsNoStoredKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	want := func(asked, resolved string) {
		t.Helper()
		if got, err := copyStoredKeys(t.Context(), database.Pool, asked); err != nil || got != resolved {
			t.Errorf("-stored-keys %q resolves to %q, %v, want %q", asked, got, err, resolved)
		}
	}
	want(copyStoredKeysCarry, copyStoredKeysCarry)
	want("", copyStoredKeysEmpty)
	keysExec(t, database, `drop table key_fills cascade`)
	want(copyStoredKeysCarry, copyStoredKeysEmpty)
}

func TestStoredKeysTakesCarryOrEmpty(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-dsn-file", file, "-target", "cloudsql", "-instance", "copy-test-1", "-instance-prefix", "copy-test-", "-prod-address", "192.0.2.1", "-check-target"}
	for _, c := range []struct {
		given []string
		want  string
	}{{nil, copyStoredKeysCarry}, {[]string{"-stored-keys", "carry"}, copyStoredKeysCarry}, {[]string{"-stored-keys", "empty"}, copyStoredKeysEmpty}} {
		if _, opts, err := parseCopyCLI(append(slices.Clone(args), c.given...)); err != nil || opts.StoredKeys != c.want {
			t.Errorf("%v reads as %q, %v, want %q", c.given, opts.StoredKeys, err, c.want)
		}
	}
	if _, _, err := parseCopyCLI(append(slices.Clone(args), "-stored-keys", "some")); err == nil || !strings.Contains(err.Error(), "-stored-keys") {
		t.Errorf("-stored-keys some: %v, want a refusal that names the flag", err)
	}
}
