package store

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlparse"
)

type recordedStatement struct{ sql, class string }

func (s recordedStatement) faults() []string {
	var faults []string
	if got := ClassOf(s.sql).String(); got != s.class {
		faults = append(faults, fmt.Sprintf("ClassOf(%.200q) = %s, want %s", s.sql, got, s.class))
	}
	if got, err := sqlparse.ClassOf(s.sql, MigrationFunctionClass); got.String() != s.class || err != nil {
		faults = append(faults, fmt.Sprintf("libpg_query class of %.200q = %v (%v), want %s", s.sql, got, err, s.class))
	}
	return faults
}

func TestClassOfAgreesWithLibpgQueryOnEachStatementTheServerSends(t *testing.T) {
	const corpus = "testdata/classof_sent.tsv.zst"
	file, err := os.Open(corpus)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sent, err := zstd.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer sent.Close()
	r := csv.NewReader(sent)
	r.Comma, r.Comment = '\t', '#'
	header, err := r.Read()
	if want := []string{"text", "class"}; err != nil || !slices.Equal(header, want) {
		t.Fatalf("%s has the columns %q (%v), want %q", corpus, header, err, want)
	}
	statements := make(chan recordedStatement)
	var readers sync.WaitGroup
	for range 3 {
		readers.Go(func() {
			for statement := range statements {
				for _, fault := range statement.faults() {
					t.Error(fault)
				}
			}
		})
	}
	records := 0
	for {
		record, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Errorf("%s after record %d: %v", corpus, records, err)
			break
		}
		records++
		statements <- recordedStatement{sql: record[0], class: record[1]}
	}
	close(statements)
	readers.Wait()
	if records == 0 {
		t.Errorf("%s holds no statement", corpus)
	}
}

func TestAWrongClassInTheCorpusIsAFault(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		statement recordedStatement
		want      []string
	}{
		{recordedStatement{"select 1", "Read"}, nil},
		{recordedStatement{"select 1", "Lock"}, []string{"ClassOf", "libpg_query"}},
		{recordedStatement{"select 1", ""}, []string{"ClassOf", "libpg_query"}},
		{recordedStatement{"telescope", "Write"}, []string{"libpg_query"}},
	} {
		faults := row.statement.faults()
		if len(faults) != len(row.want) {
			t.Errorf("%q has the faults %q, want one with each of %q", row.statement, faults, row.want)
			continue
		}
		for i, want := range row.want {
			if !strings.Contains(faults[i], want) {
				t.Errorf("%q has the fault %q, want it to hold %q", row.statement, faults[i], want)
			}
		}
	}
}
