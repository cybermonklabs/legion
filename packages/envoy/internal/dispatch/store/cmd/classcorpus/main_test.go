package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestDiffMatchesNormalizedTextAndRequiresWriteForUtility(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tsv := filepath.Join(dir, "corpus.tsv")
	const labeled = "text\tnormalized\tparse\tobserved\tclass\treason\n" +
		"select 1 from things\tselect $1 from things\tRead\tRead\tRead\t\n" +
		"select 2 from things\tselect $1 from things\tRead\tRead\tRead\t\n" +
		"select (\t\tWrite\t\tWrite\tparse error\n"
	if err := os.WriteFile(tsv, []byte(labeled), 0o600); err != nil {
		t.Fatal(err)
	}
	const census = `"select 3 from things"
"create trigger fresh_name after insert on things for each row execute function notify_insert()"
"select 4; create trigger another_name after insert on things for each row execute function notify_insert()"
"select ("
"select )"
"select id from things"
"lock table things"
`
	if err := os.WriteFile(filepath.Join(dir, "census.txt"), []byte(census), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := run([]string{"diff", "--texts", dir, "--tsv", tsv}, &stdout, &stderr)
	var missing missingTextsError
	if !errors.As(err, &missing) || missing != 3 {
		t.Errorf("diff error = %v, want 3 unlabelled texts", err)
	}
	const wantOut = `utility expects Write, store.ClassOf=Lock: "lock table things"
"select )"
"select id from things"
`
	if got := stdout.String(); got != wantOut {
		t.Errorf("diff stdout = %q, want %q", got, wantOut)
	}
	wantSummary := "read 7 SQL texts from 1 census text files under " + dir + "\n" +
		"passed 2 unlabelled utility texts classed Write\n"
	if got := stderr.String(); got != wantSummary {
		t.Errorf("diff stderr = %q, want %q", got, wantSummary)
	}
}

func TestTheCensusIsReadFromTheWholeTreeAndAnEmptyOneIsRefused(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tsv := filepath.Join(dir, "corpus.tsv")
	const labeled = "text\tnormalized\tparse\tobserved\tclass\treason\n" +
		"select 1 from things\tselect $1 from things\tRead\tRead\tRead\t\n"
	if err := os.WriteFile(tsv, []byte(labeled), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"diff", "--texts", empty, "--tsv", tsv},
		{"label", "--texts", empty, "--out", filepath.Join(dir, "labeled.tsv")},
	} {
		var stdout, stderr bytes.Buffer
		if err := run(args, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "read no SQL text") {
			t.Errorf("%s of a tree with no text = %v, want a refusal naming that it read none", args[0], err)
		}
	}

	census := filepath.Join(dir, "census")
	shard := filepath.Join(census, "envoy-go-3")
	if err := os.MkdirAll(shard, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shard, "api.txt"), []byte("\"select 2 from things\"\n\"select id from things\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tsv+".zst", encoder.EncodeAll([]byte(labeled), nil), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, labels := range []string{tsv, tsv + ".zst"} {
		var stdout, stderr bytes.Buffer
		err := run([]string{"diff", "--texts", census, "--tsv", labels}, &stdout, &stderr)
		var missing missingTextsError
		if !errors.As(err, &missing) || missing != 1 || stdout.String() != "\"select id from things\"\n" {
			t.Errorf("diff of a census in a subdirectory with %s = %v, %q; want the one unlabelled text", filepath.Base(labels), err, stdout.String())
		}
		if want := "read 2 SQL texts from 1 census text files under " + census + "\n"; !strings.HasPrefix(stderr.String(), want) {
			t.Errorf("diff stderr = %q, want it to start %q", stderr.String(), want)
		}
	}
}

func TestATextNoRunObservedIsLabelledWithNoObservedClass(t *testing.T) {
	t.Parallel()
	const (
		listing   = `"select 1 / 0"` + "\tnull\t" + `["failed"]` + "\n" + `"select id from things"` + "\tnull\t" + `["bare"]` + "\n"
		observing = `"select id from things"` + "\t" + `[{"command":"SELECT 1","rows":1,"xid":false}]` + "\n"
	)
	for _, files := range []map[string]string{
		{"a.txt": listing, "b.txt": observing},
		{"a.txt": observing, "b.txt": listing},
	} {
		dir := t.TempDir()
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(dir, "labeled.tsv")
		var stdout, stderr bytes.Buffer
		if err := run([]string{"label", "--texts", dir, "--out", out}, &stdout, &stderr); err != nil {
			t.Fatalf("label: %v", err)
		}
		labeled, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		observed := make(map[string]string)
		for _, row := range strings.Split(strings.TrimRight(string(labeled), "\n"), "\n")[1:] {
			fields := strings.Split(row, "\t")
			if len(fields) < 4 {
				t.Fatalf("labeled row %q has fewer than four fields", row)
			}
			observed[fields[0]] = fields[3]
		}
		if want := map[string]string{"select 1 / 0": "", "select id from things": "Read"}; !maps.Equal(observed, want) {
			t.Errorf("with a.txt %q, labeled observed classes %v, want %v", files["a.txt"], observed, want)
		}
	}
}

func TestAWriteIntoARelationTheTransactionCreatedIsLabelledWrite(t *testing.T) {
	t.Parallel()
	const insert = "insert into fresh select 1 where false"
	label := func(t *testing.T, lock string) string {
		t.Helper()
		dir := t.TempDir()
		line := `"` + insert + `"` + "\t" + `[{"command":"INSERT 0 0","rows":0,"xid":true,"locks":[` + lock + `]}]` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "census.txt"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "labeled.tsv")
		var stdout, stderr bytes.Buffer
		if err := run([]string{"label", "--texts", dir, "--out", out}, &stdout, &stderr); err != nil {
			t.Fatalf("label: %v", err)
		}
		labeled, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		rows := strings.Split(strings.TrimSpace(string(labeled)), "\n")
		if len(rows) != 2 {
			t.Fatalf("labeled %q, want a header and one row", labeled)
		}
		fields := strings.Split(rows[1], "\t")
		if len(fields) < 4 || fields[0] != insert {
			t.Fatalf("labeled row %q, want the insert's", rows[1])
		}
		return fields[3]
	}
	if got := label(t, `{"type":"relation","mode":"RowExclusiveLock","identity":"16384/90210","unresolved":true}`); got != "Write" {
		t.Errorf("the insert with an unresolved RowExclusiveLock is observed %q, want Write", got)
	}
	if got := label(t, `{"type":"relation","mode":"RowExclusiveLock","identity":"16384/90210"}`); got != "Lock" {
		t.Errorf("the control, the same lock with no mark, is observed %q, want Lock: the mark alone makes the difference", got)
	}
}
