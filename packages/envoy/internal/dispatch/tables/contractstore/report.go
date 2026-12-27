package contractstore

import (
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

// Report keeps the base shape beside each contraction so checks can distinguish a column added by
// this change from one that only a build newer than the pinned release knows.
type Report struct {
	Base       Snapshot           `json:"base"`
	Head       Snapshot           `json:"head"`
	Migrations []MigrationChanges `json:"migrations"`
}

func (r Report) Changes() []Change {
	var changes []Change
	for _, migration := range r.Migrations {
		changes = append(changes, migration.Changes...)
	}
	return changes
}

func (s Snapshot) Has(table, column string) bool {
	t, ok := s.Tables[table]
	if !ok {
		return false
	}
	if column == "" {
		return true
	}
	_, ok = t.Columns[column]
	return ok
}

func (c Change) Target() string {
	if c.Column == "" {
		return c.Table
	}
	return c.Table + "." + c.Column
}

// Source pairs a compiler-free artifact with its original verified source input.
type Source struct {
	Artifact contractsource.Artifact
	Files    fs.FS
}

// CheckReport judges each contraction against the pinned previous release and the change base. The
// error holds each place that it could not verify, beside the uses that it found.
// A table or column absent from the base was created by this change and needs no older build.
// A nil base means there was no change base, not that an applicable base artifact went missing.
func CheckReport(report Report, pinned Snapshot, base, previous *Source) ([]string, error) {
	var refused []string
	var relevant []Change
	for _, m := range report.Migrations {
		for _, c := range m.Changes {
			if !report.Base.Has(c.Table, c.Column) {
				continue
			}
			if !pinned.Has(c.Table, c.Column) {
				refused = append(refused, fmt.Sprintf("%s: %s (%s) was created after the pinned previous release, so that release cannot prove compatibility; wait for the previous-release pin to move", m.Migration, c.Target(), c.Kind))
				continue
			}
			relevant = append(relevant, c)
		}
	}
	if len(relevant) == 0 {
		return refused, nil
	}
	for _, schema := range []struct {
		label    string
		snapshot Snapshot
	}{
		{"the base's schema", report.Base},
		{"the pinned previous release's schema", pinned},
	} {
		uses, err := SnapshotUses(schema.snapshot, relevant)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", schema.label, err)
		}
		for _, use := range uses {
			refused = append(refused, fmt.Sprintf("in %s, %s; ship a release without that use first", schema.label, use))
		}
	}
	if previous == nil {
		return nil, fmt.Errorf("the pinned previous release has no verified execution summary")
	}
	trees := []struct {
		label   string
		source  *Source
		refused []string
		err     error
	}{
		{label: "the pinned previous release", source: previous},
		{label: "the change base", source: base},
	}
	var sources Sources
	var reads sync.WaitGroup
	for index := range trees {
		if tree := &trees[index]; tree.source != nil {
			reads.Go(func() { tree.refused, tree.err = treeRefusals(&sources, tree.label, *tree.source, relevant) })
		}
	}
	reads.Wait()
	var failures []error
	for _, tree := range trees {
		refused = append(refused, tree.refused...)
		failures = append(failures, tree.err)
	}
	return refused, errors.Join(failures...)
}

func treeRefusals(sources *Sources, label string, source Source, changes []Change) ([]string, error) {
	if source.Files == nil {
		return nil, fmt.Errorf("in %s, the original source is missing", label)
	}
	var uses []Use
	var unread error
	var executions sync.WaitGroup
	executions.Go(func() { uses, unread = ArtifactUses(source.Artifact, changes) })
	written, open := sources.Uses(source.Files, judged(source.Artifact), changes)
	executions.Wait()
	var refused []string
	for _, use := range append(uses, written...) {
		refused = append(refused, fmt.Sprintf("in %s, %s; ship a release without that use first", label, use))
	}
	var failures []error
	for _, failure := range append(eachError(unread), eachError(open)...) {
		failures = append(failures, fmt.Errorf("in %s, %w", label, failure))
	}
	return refused, errors.Join(failures...)
}

func eachError(err error) []error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return joined.Unwrap()
	}
	if err == nil {
		return nil
	}
	return []error{err}
}
