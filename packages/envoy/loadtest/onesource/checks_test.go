package onesource_test

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestACloneThatIsNoFairPlaceIsRefusedBeforeAServerStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	var buffers float64
	logs := map[string]string{}
	for name := range onesource.SilentLogs {
		var setting string
		if err := conn.QueryRow(ctx, `select setting from pg_settings where name = $1`, name).Scan(&setting); errors.Is(err, pgx.ErrNoRows) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		logs[name] = setting
	}
	if err := conn.QueryRow(ctx, `select setting::float8 from pg_settings where name = 'shared_buffers'`).Scan(&buffers); err != nil {
		t.Fatal(err)
	}
	other := maps.Clone(logs)
	other["log_error_verbosity"] = "another"
	const measurable = "track_io_timing|query id|the counts of the statements"
	for _, c := range []struct {
		name     string
		expected onesource.Expected
		says     string
	}{
		{"another setting of the log", onesource.Expected{Logs: other}, "another log_error_verbosity"},
		{"another machine", onesource.Expected{Logs: logs, Machine: "large", Given: "small"}, "another machine"},
		{"a smaller memory", onesource.Expected{Logs: logs, SharedBuffers: buffers/0.9 + 2}, "shared_buffers is below"},
		{"nine tenths of the memory", onesource.Expected{Logs: logs, Machine: "large", Given: "large", SharedBuffers: buffers / 0.9}, measurable},
	} {
		err := c.expected.Ready(ctx, onesource.NewLog(io.Discard, time.Now), conn)
		if err == nil && c.says == measurable {
			continue
		}
		if err == nil || !regexp.MustCompile(c.says).MatchString(err.Error()) {
			t.Errorf("%s: %v; want %q", c.name, err, c.says)
		}
	}
}

func TestAMaskedCopyIsRefusedWhileItsLogCouldHoldARow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	set := func(name, value string) {
		if _, err := conn.Exec(ctx, `select set_config($1, $2, false)`, name, value); err != nil {
			t.Skip("the test may not set the log of the database: ", err)
		}
	}
	ready := func(logs map[string]string) string {
		if err := (onesource.Expected{Bare: true, Logs: logs}).Ready(ctx, onesource.NewLog(io.Discard, time.Now), conn); err != nil {
			return err.Error()
		}
		return ""
	}
	if _, err := conn.Exec(ctx, `load 'auto_explain'`); err != nil {
		t.Skip("the test may not load a module: ", err)
	}
	for _, of := range []struct {
		where string
		logs  map[string]string
		loud  map[string]string
	}{
		{"on Cloud SQL", onesource.SilentLogs, map[string]string{"log_min_messages": "info"}},
		{"on a server of our own", onesource.SilentServer, map[string]string{"log_parameter_max_length": "-1", "log_parameter_max_length_on_error": "-1"}},
	} {
		for name, silent := range of.logs {
			if name != "pgaudit.log" {
				set(name, silent)
			}
		}
		if said := ready(of.logs); said != "" {
			t.Errorf("%s, a log that holds no row: %s", of.where, said)
		}
		maps.Copy(of.loud, map[string]string{
			"log_error_verbosity": "default", "log_min_error_statement": "error",
			"log_statement": "mod", "log_min_duration_statement": "1000", "log_min_duration_sample": "1000", "log_transaction_sample_rate": "0.1",
			"debug_print_parse": "on", "debug_print_rewritten": "on", "debug_print_plan": "on", "auto_explain.log_min_duration": "0",
		})
		for name, loud := range of.loud {
			set(name, loud)
			if said := ready(of.logs); said != "the database's log has another "+name+" than the terms for masked data ask" {
				t.Errorf("%s, with %s = %s: %q", of.where, name, loud, said)
			}
			set(name, of.logs[name])
		}
	}
}

func TestADatabaseThatCountsNoStatementsIsRefusedBeforeAServerStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	for _, setting := range []string{"track_io_timing", "compute_query_id"} {
		if _, err := conn.Exec(ctx, `set `+setting+` = on`); err != nil {
			t.Skip("the test may not set what a measurement needs: ", err)
		}
	}
	ready := func() error {
		return onesource.Expected{}.Ready(ctx, onesource.NewLog(io.Discard, time.Now), conn)
	}
	mustExec(t, conn, `drop extension if exists pg_stat_statements`)
	if err := ready(); err == nil || !strings.Contains(err.Error(), "the counts of the statements") {
		t.Errorf("a database without the extension: %v; want a refusal for its counts", err)
	}
	mustExec(t, conn, `create extension pg_stat_statements`)
	if err := ready(); err != nil {
		t.Errorf("a database that counts its statements: %v; want no refusal", err)
	}
}

func TestADatabaseWithAMissingIndexIsNotMeasured(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	if err := onesource.Whole(ctx, conn); err != nil {
		t.Fatalf("a database that every migration has seen: %v", err)
	}
	mustExec(t, conn, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (1, 'public', 'comments', 'not_there', now())`)
	if err := onesource.Whole(ctx, conn); err == nil || !strings.Contains(err.Error(), "is not built") {
		t.Errorf("a declared index that is missing: %v", err)
	}
	if err := onesource.Whole(ctx, conn, "another", "not_there"); err != nil {
		t.Errorf("a declared index that the control dropped: %v", err)
	}
}

func TestNothingIsMeasuredBeforeEachTextFileHasItsRowOfTheSearch(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `alter table public.artifacts rename to gone_1; alter table public.file_text rename to gone_2; alter table public.artifact_versions rename to gone_3; alter table public.search_items rename to gone_4;
		create table public.artifacts as select n as id, case when n = 5 then 'doc' else 'file' end as kind from generate_series(1, 5) n;
		create table public.file_text as select n as artifact_id, 1 as number, case when n = 4 then 'pending' else 'text' end as state from generate_series(1, 5) n;
		create table public.artifact_versions as select n as artifact_id, 1 as number from generate_series(1, 5) n;
		create table public.search_items as select 'document' as kind, '1' as id union all select 'comment', '2'`)
	writer, err := pgx.ConnectConfig(context.Background(), conn.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close(context.Background()) })
	waited := func(still time.Duration) string {
		var log bytes.Buffer
		if err := onesource.Searched(context.Background(), onesource.NewLog(&log, time.Now), conn, still, 20*time.Millisecond); err != nil {
			t.Error(err)
		}
		return log.String()
	}

	if said := waited(100 * time.Millisecond); !strings.Contains(said, `"missing":2`) {
		t.Errorf("with two files that get no row the log says %q", said)
	}
	written := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, err := writer.Exec(context.Background(), `insert into public.search_items values ('document', '2'), ('document', '3')`)
		written <- err
	}()
	if said := waited(time.Minute); !strings.Contains(said, `"missing":0`) {
		t.Errorf("once each file has its row the log says %q", said)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

func TestNothingIsReadBeforeTheIndexOfTheBlocksIsIdle(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `drop table if exists public.embedding_window_membership_repair cascade; alter table public.ask_block_state rename to gone_1;
		alter table public.comment_block_state rename to gone_2; alter table public.message_block_state rename to gone_3;
		create table public.ask_block_state (owed_at timestamptz); create table public.comment_block_state (owed_at timestamptz); create table public.message_block_state (owed_at timestamptz);
		insert into public.ask_block_state values (null)`)
	writer, err := pgx.ConnectConfig(context.Background(), conn.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close(context.Background()) })
	waited := func(within time.Duration) (string, error) {
		var log bytes.Buffer
		err := onesource.Indexed(context.Background(), onesource.NewLog(&log, time.Now), conn, within, 20*time.Millisecond)
		return log.String(), err
	}
	if said, err := waited(0); err != nil || !strings.Contains(said, `"idle":true`) {
		t.Errorf("a build without the work of one release: %v, %q", err, said)
	}
	for _, c := range []struct{ owes, done, says string }{
		{`create table public.embedding_window_membership_repair (completed_at timestamptz); insert into public.embedding_window_membership_repair values (null)`,
			`update public.embedding_window_membership_repair set completed_at = now()`, `"repaired":false,"owed":0`},
		{`insert into public.ask_block_state values (now())`, `update public.ask_block_state set owed_at = null`, `"repaired":true,"owed":1`},
		{`insert into public.comment_block_state values (now())`, `update public.comment_block_state set owed_at = null`, `"repaired":true,"owed":1`},
		{`insert into public.message_block_state values (now())`, `update public.message_block_state set owed_at = null`, `"repaired":true,"owed":1`},
	} {
		mustExec(t, conn, c.owes)
		if said, err := waited(50 * time.Millisecond); err == nil || err.Error() != "the index of the blocks was not idle in time" || strings.Count(said, "\n") != 1 || !strings.Contains(said, c.says) {
			t.Errorf("after %s: %v, %q", c.owes, err, said)
		}
		written := make(chan error, 1)
		go func() {
			time.Sleep(100 * time.Millisecond)
			_, err := writer.Exec(context.Background(), c.done)
			written <- err
		}()
		if said, err := waited(time.Minute); err != nil || strings.Count(said, `"idle":true`) != 1 {
			t.Errorf("once %s: %v, %q", c.done, err, said)
		}
		if err := <-written; err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheQueueThatOnlyALaterBuildEmptiesIsCounted(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	for _, c := range []struct{ change, want string }{
		{`alter table public.meaning_vectors_repeat_queue rename to gone; create table public.meaning_vectors_repeat_queue as select generate_series(1, 7)`, `"rows":7`},
		{`drop table public.meaning_vectors_repeat_queue`, ""},
	} {
		mustExec(t, conn, c.change)
		var log bytes.Buffer
		if err := onesource.Untaken(context.Background(), onesource.NewLog(&log, time.Now), conn); err != nil {
			t.Fatal(err)
		}
		if said := log.String(); (said == "") != (c.want == "") || !strings.Contains(said, c.want) {
			t.Errorf("after %q the log says %q; want %s", c.change, said, c.want)
		}
	}
}

func TestTheStatisticsAreReadAnewForEveryTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	mustExec(t, conn, `create table public.in_parts (id int) partition by range (id)`)
	mustExec(t, conn, `create table public.in_parts_1 partition of public.in_parts for values from (0) to (9)`)
	for _, vacuum := range []bool{true, false} {
		if err := onesource.Freshen(ctx, conn, vacuum); err != nil {
			t.Errorf("vacuum %v: %v", vacuum, err)
		}
	}
}

func TestATableThatTheVacuumLeavesOutIsNoticed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	var stranger string
	if err := conn.QueryRow(ctx, `select 'stranger_' || pg_backend_pid() || '_' || floor(extract(epoch from now()))`).Scan(&stranger); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `create role `+stranger)
	mustExec(t, conn, `grant `+stranger+` to current_user with set true`)
	mustExec(t, conn, `set role `+stranger)
	defer func() {
		mustExec(t, conn, `reset role`)
		mustExec(t, conn, `drop role `+stranger)
	}()
	for _, vacuum := range []bool{true, false} {
		if err := onesource.Freshen(ctx, conn, vacuum); err == nil || !strings.Contains(err.Error(), "left out") {
			t.Errorf("vacuum %v by a login that owns no table: %v", vacuum, err)
		}
	}
}

func TestAMigrationThatTheBuildDoesNotKnowStopsTheRun(t *testing.T) {
	t.Parallel()
	const whole = "versions: schema_migrations records 3 versions: 3 record what this build records of their file, 0 refuse\n"
	const unknown = "versions: NO FILE version 1767139200: this build has no migration of that version; the database ran one this build does not hold\n"
	for _, c := range []struct {
		name, said string
		allowed    []int64
		says       string
	}{
		{"all known", whole + "versions: ok\n", nil, ""},
		{"one unknown", whole + unknown, []int64{1767139201}, "version 1767139200"},
		{"one unknown that may be there", whole + unknown, []int64{1767139200}, ""},
		{"a changed file", whole + "versions: REFUSED a-planted-word\n", nil, "refuses"},
		{"one still to come", whole + "versions: pending, applied at the next boot: a-planted-word\n", nil, "still to come"},
		{"no answer", "versions: connect: a-planted-word\n", nil, "did not read"},
	} {
		var log bytes.Buffer
		err := onesource.Known(onesource.NewLog(&log, time.Now), c.said, c.allowed)
		if c.says == "" && err != nil || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) || err != nil && strings.Contains(err.Error()+log.String(), "planted") {
			t.Errorf("%s: %v; want %q", c.name, err, c.says)
		}
	}
}

func TestARecordInAFileOutlivesTheProgram(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	file := onesource.InFile(filepath.Join(t.TempDir(), "record.json"))
	record, err := file.Read(ctx)
	if err != nil || record.First != nil {
		t.Fatalf("no file yet: %+v, %v", record, err)
	}
	record.First = &onesource.FirstHalf{Copy: "a-copy", Hours: 2.5}
	if err := file.Write(ctx, record); err != nil {
		t.Fatal(err)
	}
	if again, err := file.Read(ctx); err != nil || again.First == nil || again.First.Copy != "a-copy" || again.First.Hours != 2.5 {
		t.Errorf("read again: %+v, %v", again.First, err)
	}
	if err := os.WriteFile(string(file), []byte("a-planted-word"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Read(ctx); err == nil || strings.Contains(err.Error(), "planted") {
		t.Errorf("a broken file: %v", err)
	}
}

func TestTheCommandOfTheValuesRefusesInputsThatCannotRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	copied := []string{"-database-file", file("copy", "postgres://a-planted-word@127.0.0.1:1/nowhere?sslmode=disable")}
	perhaps := []string{"-database-file", file("perhaps", "postgres://a-planted-word@127.0.0.1:1/nowhere?sslmode=prefer")}
	hidden := []string{"-database-file", file("hidden", "postgres://a-planted-word@127.0.0.1:1/nowhere?sslmode=require")}
	servers := []string{"-server", "older=/a", "-server", "head=/b"}
	common := []string{"-dir", dir, "-environment-file", file("environment", "DISPATCH_AGENT_TOKEN=a-planted-word")}
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"no directory", slices.Concat(copied, servers), "-dir is required"},
		{"one server", slices.Concat(copied, common, servers[:2]), "-server is required two times or more"},
		{"a server two times", slices.Concat(copied, common, servers, servers[:2]), "-server is <build>=<file>"},
		{"no copy", slices.Concat(common, servers), "-database-file is required"},
		{"no address in the file", slices.Concat(common, servers, []string{"-database-file", file("none", "a-planted-word")}), "holds no address"},
		{"two short answers", slices.Concat(copied, common, servers, []string{"-short-answers", "2"}), "-short-answers is 0 or at least 3"},
		{"a long wait on a masked copy", slices.Concat(hidden, common, servers, []string{"-masked", "-longest", "2001ms"}), "-longest is at most 2s"},
		{"a masked copy that is read in the open", slices.Concat(copied, common, servers, []string{"-masked"}), "a masked copy is read over an encrypted connection alone"},
		{"a masked copy that may be read in the open", slices.Concat(perhaps, common, servers, []string{"-masked"}), "a masked copy is read over an encrypted connection alone"},
		{"a copy that does not answer", slices.Concat(copied, common, servers), "connecting to the"},
		{"a masked copy that does not answer", slices.Concat(hidden, common, servers, []string{"-masked"}), "connecting to the"},
	} {
		fs := flag.NewFlagSet("values-kept", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var out bytes.Buffer
		err := onesource.RunKept(context.Background(), fs, func(fs *flag.FlagSet, args []string) error { return fs.Parse(args) }, nil, c.args, &out)
		if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error()+out.String(), "planted") {
			t.Errorf("%s: %v; want %q and no value of a file", c.name, err, c.says)
		}
	}
}

func TestTheListsCommandRefusesInputsThatCannotRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	clone, environment, token := file("clone", "postgres://a-planted-word@127.0.0.1:1/nowhere"), file("environment", "A=b"), file("token", "a-planted-word")
	whole := []string{"-clone-file", clone, "-environment-file", environment, "-agent-token-file", token, "-dir", dir, "-record", filepath.Join(dir, "record")}
	program := file("program", "a-planted-word")
	servers := []string{"-server", "original=" + program, "-server", "before=" + program, "-server", "fill=" + program, "-server", "graph=" + program}
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"no directory", nil, "-dir is required"},
		{"no clone", whole[2:], "-clone-file is required"},
		{"no record", whole[:8], "-record is required"},
		{"no server that deletes", append(whole, servers...), "missing for the build deletes"},
		{"an unknown build", append(whole, "-server", "other=/a"), "-server is <build>=<file>"},
		{"an unknown step", append(whole, "-step-hours", "h=1"), "-step-hours is"},
		{"a load without a judge", append(append(whole, servers...), "-skip-deletion", "-load-file", file("load", `{"load": ["a-planted-word"], "window": "w"}`)), "-load-file names no"},
		{"no address in the file", append(append([]string{"-clone-file", token, "-skip-deletion"}, whole[2:]...), servers...), "holds no address"},
		{"a cluster without a script", append(whole, "-cluster-file", file("cluster", `{"namespace": "a-planted-word"}`)), "-cluster-file lacks script"},
		{"masked clones in the cluster whose size nobody checks", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-effective-cache-size", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("sized", `{}`)), "masked clones need"},
		{"masked clones of unknown size", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("keyed", `{"machine_key": "tier"}`)), "masked clones need"},
		{"masked clones of known size", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-effective-cache-size", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("all", `{"machine_key": "tier", "sslmode": "require"}`)), "-cluster-file lacks script"},
		{"masked clones that are read in the open", append(whole, append(servers, "-masked", "-half", "1")...), "a masked copy is read over an encrypted connection alone"},
		{"masked clones in the cluster that are read in the open", append(whole, "-masked", "-expect-shared-buffers", "9", "-expect-effective-cache-size", "9", "-expect-machine", "a-planted-word", "-cluster-file", file("open", `{"machine_key": "tier", "sslmode": "prefer"}`)), "a masked copy is read over an encrypted connection alone"},
		{"too few runs of each item on masked clones", append(whole, "-masked", "-runs", "29"), "-runs is at least 30"},
		{"a cluster with a word that nobody knows", append(whole, "-cluster-file", file("other", `{"a-planted-word": 1}`)), "the file of -cluster-file"},
		{"an attendant without a token", []string{"-dir", dir, "-attend", dir, "-environment-file", environment}, "holds no token of the agents"},
		{"the token of the environment, and a clone that does not answer", append(append(slices.Concat(whole[:2], []string{"-environment-file", file("with", "A=b\nDISPATCH_AGENT_TOKEN=a-planted-word")}, whole[6:]), servers...), "-skip-deletion"), "the first clone: connecting to the clone"},
		{"a server that is not there", append(append(slices.Clone(whole), "-server", "original=/a-planted-word", "-server", "before=/b", "-server", "fill=/c", "-server", "graph=/d"), "-skip-deletion"), "the server of the build original"},
		{"a clone that does not answer", append(append(whole, servers...), "-skip-deletion"), "the first clone: connecting to the clone"},
	} {
		fs := flag.NewFlagSet("one-source-lists", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var out bytes.Buffer
		err := onesource.RunLists(context.Background(), fs, func(fs *flag.FlagSet, args []string) error { return fs.Parse(args) }, onesource.Also{}, c.args, &out)
		if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error()+out.String(), "planted") {
			t.Errorf("%s: %v; want %q and no value of a file", c.name, err, c.says)
		}
	}
}
