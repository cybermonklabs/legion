package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestDiffNamesATextWhoseTokensNoRecordHolds(t *testing.T) {
	t.Parallel()
	const labeled = "text\tclass\n" +
		"select 1 from things\tRead\n" +
		"select name from things where id = $1 and owner = $2 and name <> ''\tRead\n"
	const census = `"SELECT 3 from things -- the same statement"
"create trigger fresh_name after insert on things for each row execute function notify_insert()"
"select id from things"
"select name from things where id = $1 and owner = $2 and name <> $3"
"select name from things where id = $1 and owner = $2 or name <> $3"
"lock table things"
`
	const want = `"lock table things"
"select id from things"
"select name from things where id = $1 and owner = $2 or name <> $3"
`
	dir := t.TempDir()
	shard := filepath.Join(dir, "census", "shard-3")
	if err := os.MkdirAll(shard, 0o700); err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	tsv := filepath.Join(dir, "corpus.tsv")
	for path, content := range map[string][]byte{
		filepath.Join(shard, "api.txt"): []byte(census), tsv: []byte(labeled), tsv + ".zst": encoder.EncodeAll([]byte(labeled), nil),
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, labels := range []string{tsv, tsv + ".zst"} {
		var stdout, stderr bytes.Buffer
		err := run([]string{"diff", "--texts", filepath.Join(dir, "census"), "--tsv", labels}, &stdout, &stderr)
		var missing missingTextsError
		if !errors.As(err, &missing) || missing != 3 || stdout.String() != want {
			t.Errorf("diff with %s = %v and names %q, want 3 texts, %q", filepath.Base(labels), err, stdout.String(), want)
		}
	}
}

func TestLabelRecordsEachRunOfTokensOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const census = `"select id from things where id = 7"
"select id from things where id = 8"
"savepoint read_12"
"explain savepoint read_12"
"delete from things"
"lock table things"
`
	if err := os.WriteFile(filepath.Join(dir, "census.txt"), []byte(census), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "labeled.tsv")
	var stdout, stderr bytes.Buffer
	if err := run([]string{"label", "--texts", dir, "--out", out}, &stdout, &stderr); err != nil {
		t.Fatalf("label: %v\n%s", err, stdout.String())
	}
	labeled, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := "text\tclass\nlock table things\tLock\ndelete from things\tWrite\nselect id from things where id = 7\tRead\n"; string(labeled) != want {
		t.Errorf("label wrote %q, want %q", labeled, want)
	}
}

func TestLabelWritesNoCorpusWhereTheReadersDisagree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "labeled.tsv")
	if err := os.WriteFile(filepath.Join(dir, "census.txt"), []byte("\"select 1\"\n\"select U&\\\"id\\\" from things\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := run([]string{"label", "--texts", dir, "--out", out}, &stdout, &stderr)
	var disagreements disagreementsError
	if !errors.As(err, &disagreements) || disagreements != 1 {
		t.Errorf("label error = %v, want one disagreement", err)
	}
	if want := `store.ClassOf=Write libpg_query=Read (<nil>): "select U&\"id\" from things"` + "\n"; stdout.String() != want {
		t.Errorf("label stdout = %q, want %q", stdout.String(), want)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("label left a corpus behind: %v", err)
	}
}

func TestACensusWithNoTextIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"diff", "--texts", dir, "--tsv", filepath.Join(dir, "corpus.tsv")},
		{"label", "--texts", dir, "--out", filepath.Join(dir, "labeled.tsv")},
	} {
		var stdout, stderr bytes.Buffer
		if err := run(args, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "read no SQL text") {
			t.Errorf("%s of a tree with no text = %v, want a refusal that says so", args[0], err)
		}
	}
}
