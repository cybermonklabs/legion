package store

import (
	"encoding/csv"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestClassOfAgreesWithLibpgQuery(t *testing.T) {
	const corpus = "testdata/classof_sent.tsv.zst"
	file, err := os.Open(corpus)
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is missing; the statement census writes it", corpus)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sent, err := zstd.NewReader(file)
	if err != nil {
		t.Fatalf("%s: %v", corpus, err)
	}
	defer sent.Close()
	r := csv.NewReader(sent)
	r.Comma, r.Comment = '\t', '#'
	header, err := r.Read()
	if err != nil {
		t.Fatalf("%s header: %v", corpus, err)
	}
	text, normalized, class := slices.Index(header, "text"), slices.Index(header, "normalized"), slices.Index(header, "class")
	if text < 0 || normalized < 0 || class < 0 {
		t.Fatalf("%s needs text, normalized and class columns, got %q", corpus, header)
	}
	agreement, err := checkRecordedClasses(classWorkers, func() (recordedStatement, error) {
		record, err := r.Read()
		if err != nil {
			return recordedStatement{}, err
		}
		return recordedStatement{sql: record[text], normalized: record[normalized], class: record[class]}, nil
	})
	if err != nil {
		t.Errorf("%s after record %d: %v", corpus, agreement.records, err)
	}
	if agreement.checked != agreement.records {
		t.Errorf("%s: checked %d of %d records", corpus, agreement.checked, agreement.records)
	}
	for _, fault := range agreement.faults {
		t.Errorf("%s record %d: %q", corpus, fault.record, fault.why)
	}
	if want := max(4096, 2*agreement.records); classCacheBound != want {
		t.Errorf("classCacheBound = %d, want max(4096, 2*%d) = %d: the spec sets it at twice the %d records of %s",
			classCacheBound, agreement.records, want, agreement.records, corpus)
	}
}
