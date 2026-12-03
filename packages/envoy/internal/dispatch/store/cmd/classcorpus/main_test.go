package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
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
	const wantSummary = "passed 2 unlabelled utility texts classed Write\n"
	if got := stderr.String(); got != wantSummary {
		t.Errorf("diff stderr = %q, want %q", got, wantSummary)
	}
}
