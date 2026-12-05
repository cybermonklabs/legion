package main

import (
	"bytes"
	"errors"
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
