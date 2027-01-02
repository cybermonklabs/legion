package onesource_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestAStatementIsOutlinedByItsVerbsAndTheNamesOfTheDatabase(t *testing.T) {
	t.Parallel()
	names := map[string]bool{"comments": true, "messages": true, "message_comments_make": true}
	for _, c := range []struct{ statement, want string }{
		{"with owed as (select id from public.messages where body = 'a secret' limit $1)\n\tinsert into comments select * from message_comments_make(array(select id from owed))", "select messages insert comments select message_comments_make select"},
		{"UPDATE comments SET body = $a$a secret$a$, \"Secret\" = E'it\\'s a secret' WHERE id = 7", "update comments set"},
		{"", ""},
		{strings.Repeat("comments messages ", 40), strings.TrimSpace(strings.Repeat("comments messages ", 20))},
	} {
		if got := onesource.Outlined(c.statement, names); string(got) != c.want {
			t.Errorf("the outline of %q is %q; want %q", c.statement, got, c.want)
		}
	}
}

func TestTheLogSaysWhatTheMigrateStepRunsWhileItRuns(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	conn := connected(t)
	mustExec(t, conn, `create table public.written_beside (n int); create table public.read_beside (n int); select pg_advisory_lock(10253)`)
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	station := &onesource.Station{
		Log: onesource.NewLog(log, time.Now), Dir: t.TempDir(), Looks: 20 * time.Millisecond, Database: conn.Config(), Program: func(onesource.Build) string { return self },
		Settings: []string{asServer + "=says", migrates + "=select pg_advisory_lock(10253), 'a secret', (select count(*) from public.read_beside)"},
	}
	other := conn.Config()
	other.RuntimeParams["application_name"] = "a-planted-name"
	beside, err := pgx.ConnectConfig(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = beside.Close(t.Context()) }()
	mustExec(t, beside, `begin; select count(*) from public.written_beside`)
	migrated := make(chan error, 1)
	go func() { migrated <- station.Migrate(t.Context(), "older") }()
	until := func(words string) {
		t.Helper()
		for end := time.Now().Add(40 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			said, err := os.ReadFile(log.Name())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(said), words) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("the log lacks %s:\n%s", words, said)
			}
		}
	}
	until(`"what":"what the migrate step runs now","build":"older","state":"active","waits_for":"Lock advisory","for":`)
	until(`"statement":"select read_beside"}`)
	mustExec(t, conn, `insert into public.written_beside select generate_series(1, 300)`)
	mustExec(t, conn, `select pg_stat_force_next_flush()`)
	until(`"what":"rows that were written since the last look","build":"older","table":"written_beside","rows":300}`)
	mustExec(t, conn, `insert into public.written_beside select generate_series(1, 20)`)
	mustExec(t, conn, `select pg_stat_force_next_flush()`)
	until(`"table":"written_beside","rows":20}`)
	mustExec(t, conn, `select pg_advisory_unlock(10253)`)
	if err := <-migrated; err != nil {
		t.Fatal(err)
	}
	said, err := os.ReadFile(log.Name())
	if err != nil || strings.Contains(string(said), "secret") || strings.Contains(string(said), "idle in transaction") {
		t.Errorf("the log holds a value or the step of another program, or cannot be read: %v\n%s", err, said)
	}
	time.Sleep(100 * time.Millisecond)
	if later, err := os.ReadFile(log.Name()); err != nil || len(later) != len(said) {
		t.Errorf("the looks go on after the step: %v\n%s", err, later[len(said):])
	}
}

func TestALookThatFailsIsNamedOnce(t *testing.T) {
	t.Parallel()
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	nowhere, err := pgx.ParseConfig("host=" + t.TempDir() + " user=nobody dbname=none")
	if err != nil {
		t.Fatal(err)
	}
	stop := onesource.Running(t.Context(), &onesource.Station{Log: onesource.NewLog(log, time.Now), Looks: 5 * time.Millisecond, Database: nowhere}, "older")
	defer stop()
	const failed = `"what":"a look at what the migrate step runs failed, and the next ones are not named","build":"older"`
	for end := time.Now().Add(40 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		said, err := os.ReadFile(log.Name())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(said), failed) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the log names no look that failed:\n%s", said)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if said, err := os.ReadFile(log.Name()); err != nil || strings.Count(string(said), failed) != 1 {
		t.Errorf("a look that fails is named more than once: %v\n%s", err, said)
	}
}
