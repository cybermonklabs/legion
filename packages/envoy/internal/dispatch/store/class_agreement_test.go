package store

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlparse"
)

const classWorkers = 3

type recordedStatement struct{ sql, normalized, class string }

type classFault struct {
	record int
	why    []string
}

type classAgreement struct {
	records, checked int
	faults           []classFault
}

func recordedClassFaults(statement recordedStatement) (faults []string) {
	classes := []Class{Read, Lock, Write, Copy, Batch, Bookkeeping}
	recorded := slices.IndexFunc(classes, func(class Class) bool { return class.String() == statement.class })
	if recorded < 0 {
		return []string{fmt.Sprintf("%q is no class", statement.class)}
	}
	want := classes[recorded]
	if got := ClassOf(statement.sql); got != want {
		faults = append(faults, fmt.Sprintf("ClassOf(%.200q) = %v, want %v", statement.sql, got, want))
	}
	if got, err := sqlparse.ClassOf(statement.sql, MigrationFunctionClass); got != want || err != nil {
		faults = append(faults, fmt.Sprintf("libpg_query class of %.200q = %v (%v), want %v", statement.sql, got, err, want))
	}
	if statement.normalized != "" {
		if got := ClassOf(statement.normalized); got != want {
			faults = append(faults, fmt.Sprintf("ClassOf(%.200q) = %v, want %v, normalized", statement.normalized, got, want))
		}
	}
	return faults
}

func checkRecordedClasses(workers int, next func() (recordedStatement, error)) (classAgreement, error) {
	type read struct {
		recordedStatement
		record int
		faults []string
	}
	queue := make(chan read, workers)
	parts := make([]classAgreement, workers)
	var wg sync.WaitGroup
	for i := range parts {
		wg.Go(func() {
			for statement := range queue {
				parts[i].checked++
				if faults := append(statement.faults, recordedClassFaults(statement.recordedStatement)...); len(faults) != 0 {
					parts[i].faults = append(parts[i].faults, classFault{statement.record, faults})
				}
			}
		})
	}
	var whole classAgreement
	var failed error
	classes := map[string]string{}
	for {
		statement, err := next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				failed = err
			}
			break
		}
		whole.records++
		var faults []string
		if first, found := classes[statement.normalized]; !found {
			classes[statement.normalized] = statement.class
		} else if first != statement.class {
			faults = []string{fmt.Sprintf("its normalized text is also recorded as %q", first)}
		}
		queue <- read{statement, whole.records, faults}
	}
	close(queue)
	wg.Wait()
	for _, part := range parts {
		whole.checked += part.checked
		whole.faults = append(whole.faults, part.faults...)
	}
	slices.SortFunc(whole.faults, func(a, b classFault) int { return cmp.Compare(a.record, b.record) })
	return whole, failed
}
