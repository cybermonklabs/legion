package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// The census is read from the whole tree under --texts, its subdirectories included, and a tree
// that holds no text is refused: a run that read nothing would pass every text it never saw.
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
	var stdout, stderr bytes.Buffer
	err := run([]string{"diff", "--texts", census, "--tsv", tsv}, &stdout, &stderr)
	var missing missingTextsError
	if !errors.As(err, &missing) || missing != 1 || stdout.String() != "\"select id from things\"\n" {
		t.Errorf("diff of a census in a subdirectory = %v, %q; want the one unlabelled text", err, stdout.String())
	}
	if want := "read 2 SQL texts from 1 census text files under " + census + "\n"; !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("diff stderr = %q, want it to start %q", stderr.String(), want)
	}
}

// A text no run observed carries its causes in a third column. The label reads such a line and
// leaves the text's observed class empty, and a text that one file lists as unobserved and another
// file's run observed keeps the class its observation gives, whichever of the two files the walk
// reads first.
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

// A relation the observed transaction created is in no pg_class the census's own connection reads,
// so its RowExclusiveLock comes back unresolved, with no name or kind. A zero-row INSERT into it
// then holds that lock alone, and the label is Write, the class a write into any table would take.
// The same lock with an empty kind and no mark labels the INSERT a Lock: the mark is what keeps
// the census from understating the write.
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
