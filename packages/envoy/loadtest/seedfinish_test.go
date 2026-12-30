package main

import (
	"errors"
	"flag"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedFinishResolve(t *testing.T, args ...string) (seedFinishFlags, error) {
	t.Helper()
	fs := flag.NewFlagSet("seed-finish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var f seedFinishFlags
	f.register(fs)
	if err := parseArgs(fs, args); err != nil {
		return f, err
	}
	return f, f.resolve()
}

func TestSeedFinishReadsItsCredentialsFromFiles(t *testing.T) {
	const (
		pg          = "postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require"
		token       = "dispatch-agent-token"
		dispatchURL = "http://10.138.0.21:8766"
	)
	pgFile := credentialFileAt(t, "pg-url", pg+"\n")
	tokenFile := credentialFileAt(t, "dispatch-token", token+" \t\n")
	bothFiles := func() []string {
		return []string{"-pg-file", pgFile, "-url", dispatchURL, "-token-file", tokenFile, "-boot-fills", "none"}
	}
	given := func(replace, with string) []string {
		args := bothFiles()
		for i, a := range args {
			if a == replace {
				args[i] = with
			}
		}
		return args
	}

	f, err := seedFinishResolve(t, bothFiles()...)
	if err != nil {
		t.Fatalf("seed-finish given both its credentials as files was refused: %v", err)
	}
	if f.pg != pg || f.token != token {
		t.Errorf("-pg is %q and -token %q, want each its file's content with the trailing white space trimmed",
			redactPG(f.pg), f.token)
	}

	_, err = seedFinishResolve(t, append(bothFiles(), "-pg", "postgres://dispatch@10.139.0.3:5432/dispatch")...)
	var both *bothCredentialFormsError
	if !errors.As(err, &both) || both.Flag != "-pg" || both.FileFlag != "-pg-file" {
		t.Errorf("-pg given with -pg-file too: refusal %v, want one naming the two forms", err)
	}
	const fileSecret = "file-secret-4c2e"
	unparsed := "host=10.139.0.3 user=dispatch password = '" + fileSecret + "' sslmode=invalid"
	_, err = seedFinishResolve(t, given(pgFile, credentialFileAt(t, "unparsed-pg", unparsed+"\n"))...)
	if err == nil || !strings.Contains(err.Error(), "is not a Postgres URL") || strings.Contains(err.Error(), fileSecret) {
		t.Errorf("a -pg-file pgx cannot parse: refusal %v, want one naming -pg without the password", err)
	}
	for _, c := range []struct{ fileFlag, file string }{{"-pg-file", pgFile}, {"-token-file", tokenFile}} {
		absent := filepath.Join(t.TempDir(), "absent")
		for _, bad := range []string{absent, credentialFileAt(t, "empty", "\n")} {
			_, err := seedFinishResolve(t, given(c.file, bad)...)
			if err == nil || !strings.Contains(err.Error(), c.fileFlag) || !strings.Contains(err.Error(), bad) {
				t.Errorf("%s %s: refusal %v, want one naming the flag and the path", c.fileFlag, bad, err)
			}
		}
	}

	if _, err := seedFinishResolve(t); err == nil || !strings.Contains(err.Error(), "-pg or -pg-file is required") {
		t.Errorf("no -pg and no -pg-file: refusal %v, want one naming both forms", err)
	}
	_, err = seedFinishResolve(t, "-pg-file", pgFile, "-url", dispatchURL)
	if err == nil || !strings.Contains(err.Error(), "-token-file is required with -url") {
		t.Errorf("-url with no bearer file: refusal %v, want one naming -token-file", err)
	}
}

func seedFinishOn(t *testing.T, db *store.Store, bootFills string) error {
	t.Helper()
	pgFile := credentialFileAt(t, "pg-url", db.Pool.Config().ConnString()+"\n")
	return runSeedFinish([]string{"-pg-file", pgFile, "-timeout", "1ms", "-boot-fills", bootFills})
}

func setBootFillDone(t *testing.T, db *store.Store, fill string, done bool) {
	t.Helper()
	tag, err := db.Pool.Exec(t.Context(), "update public."+fill+" set done = $1", done)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set %s.done %t: %d rows, %v; its migration inserts one", fill, done, tag.RowsAffected(), err)
	}
}

func TestSeedFinishEndsWhereTheBuildRunsNoBootFill(t *testing.T) {
	db := storetest.Open(t)
	for _, fill := range seedFills {
		setBootFillDone(t, db, fill, false)
	}
	if err := seedFinishOn(t, db, "none"); err != nil {
		t.Fatalf("seed-finish waited on progress rows that this build never marks done: %v", err)
	}
	var recorder bool
	if err := db.Pool.QueryRow(t.Context(), "select to_regclass('public.loadtest_event_commits') is not null").Scan(&recorder); err != nil || !recorder {
		t.Errorf("seed-finish ended without its last step, the commit-time trigger (%v)", err)
	}
}

func TestSeedFinishWaitsForEachBootFillTheBuildRuns(t *testing.T) {
	db := storetest.Open(t)
	for _, fill := range seedFills {
		setBootFillDone(t, db, fill, true)
	}
	every := strings.Join(seedFills, ",")
	for _, fill := range seedFills {
		setBootFillDone(t, db, fill, false)
		if err := seedFinishOn(t, db, every); err == nil || !strings.Contains(err.Error(), fill+" still holds 1 row not done") {
			t.Errorf("seed-finish with %s not done: %v, want it to wait on that fill until its timeout", fill, err)
		}
		setBootFillDone(t, db, fill, true)
	}
	if err := seedFinishOn(t, db, every); err != nil {
		t.Errorf("seed-finish with every fill done: %v", err)
	}
}

func TestSeedFinishRefusesBootFillsItCannotWaitFor(t *testing.T) {
	pg := []string{"-pg", "postgres://dispatch@10.139.0.3:5432/dispatch"}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "-boot-fills is required"},
		{[]string{"-boot-fills", ""}, "-boot-fills is required"},
		{[]string{"-boot-fills", "priority_members_fill,issue_last_event_fill"}, `"issue_last_event_fill"`},
		{[]string{"-boot-fills", "none,issue_resolved_fill"}, `"none"`},
	} {
		if _, err := seedFinishResolve(t, append(pg, c.args...)...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("seed-finish %q: refusal %v, want one naming %s", c.args, err, c.want)
		}
	}
}
