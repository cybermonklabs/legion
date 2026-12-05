package metrics

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// observationsBaseCommit is the commit of cybermonklabs/legion baseObservationsStatement was
// copied from: main at fa1a7917, the base of dispatch://INFRA-7958.
const observationsBaseCommit = "fa1a7917"

// baseObservationsStatement is readObservations' statement at fa1a7917 of cybermonklabs/legion
// (legion/metrics/population.go), frozen verbatim as the oracle of the marks a rewrite of the read
// answers: every observation of the issues, in the order they were observed and, of two at one
// moment, written.
const baseObservationsStatement = `
		select issue_key, field, value::text, observed_at
		from legion_observations
		where project = $1 and issue_key = any($2)
		order by observed_at, id
	`

// baseReadObservations is readObservations at fa1a7917 of cybermonklabs/legion, its statement
// (baseObservationsStatement) and its loop both frozen: each row is appended to its field's marks
// of its issue, in the order the statement answers it, and a row of an issue the population does
// not hold is dropped.
func baseReadObservations(ctx context.Context, tx pgx.Tx, p *Population, project string, keys []string) error {
	rows, err := tx.Query(ctx, baseObservationsStatement, project, keys)
	if err != nil {
		return fmt.Errorf("read the Legion observations of %s: %w", project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, field, value string
		var at time.Time
		if err := rows.Scan(&key, &field, &value, &at); err != nil {
			return fmt.Errorf("scan a Legion observation: %w", err)
		}
		issue := p.Issues[key]
		if issue == nil {
			continue
		}
		issue.Observed[field] = append(issue.Observed[field], Mark{At: at, Value: value})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the Legion observations of %s: %w", project, err)
	}
	return nil
}

// marksText is one issue's Observed as one line a field at a time, the fields in name order and
// each field's marks in the order the read appended them, so two reads compare mark for mark and
// a difference prints whole.
func marksText(observed map[string][]Mark) string {
	var lines []string
	for _, field := range slices.Sorted(maps.Keys(observed)) {
		marks := make([]string, 0, len(observed[field]))
		for _, mark := range observed[field] {
			marks = append(marks, mark.At.UTC().Format(time.RFC3339Nano)+"="+mark.Value)
		}
		lines = append(lines, field+": "+strings.Join(marks, ", "))
	}
	return strings.Join(lines, "\n    ")
}

// TestTheObservationsReadAnswersTheBasesMarks (R2, the same facts): readObservations answers each
// issue's Observed, field by field and mark for mark in order, as the base's read
// (baseReadObservations, fa1a7917) does, over observations of the project LEG whose fields
// interleave in time, two fields of one issue observed at one moment, an observation inserted
// after a later one of its field (its id above the later one's, as a daemon whose clock runs
// ahead of Dispatch's leaves it), the project's admission block under the empty issue key, which
// is no issue the read asks about, an issue of LEG the read does not ask about, and the project
// OTH, whose issue the read asks about and whose observations of a key of LEG it must not answer.
// Each read runs in a repeatable-read, read-only transaction, as readSampled opens it.
func TestTheObservationsReadAnswersTheBasesMarks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool

	type observation struct {
		project, issue, field, value string
		at                           time.Time
	}
	claim := legion.ClaimFieldPrefix + "implementer"
	// The rows go in one at a time in this order, so each row's id follows the one before it.
	observations := []observation{
		{"LEG", "LEG-1", legion.FieldPhase, `"implementing"`, hour(1)},
		{"LEG", "LEG-1", claim, `"working"`, hour(1.5)},
		{"LEG", "LEG-1", legion.FieldSlot, `2`, hour(2)},
		// Two fields of LEG-1 at one moment.
		{"LEG", "LEG-1", legion.FieldPhase, `"testing"`, hour(2)},
		{"LEG", "LEG-1", claim, `"idle"`, hour(2.5)},
		{"LEG", "LEG-1", legion.FieldPhase, `"reviewing"`, hour(3)},
		{"LEG", "LEG-1", legion.FieldSlot, `null`, hour(4)},
		{"LEG", "LEG-2", legion.FieldPhase, `"reviewing"`, hour(5)},
		{"LEG", "LEG-2", legion.FieldTree, `"LEG-1"`, hour(1)},
		// Observed before the row inserted just above it, and written after it.
		{"LEG", "LEG-2", legion.FieldPhase, `"implementing"`, hour(2)},
		{"LEG", "LEG-2", legion.FieldWaitingOn, `{"kind":"ask","since":"2026-10-01T03:00:00Z"}`, hour(3)},
		{"LEG", "LEG-2", legion.FieldPhase, `"testing"`, hour(4)},
		{"LEG", "LEG-3", legion.FieldPhase, `"implementing"`, hour(1)},
		{"LEG", legion.AdmissionKey, legion.FieldAdmission, `{"waiting":["LEG-1"]}`, hour(2)},
		{"OTH", "OTH-1", legion.FieldPhase, `"implementing"`, hour(1)},
		{"OTH", "LEG-1", legion.FieldPhase, `"done"`, hour(2.25)},
	}
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('LEG', 'LEG', 'alice'), ('OTH', 'OTH', 'alice')
	`); err != nil {
		t.Fatalf("write the projects: %v", err)
	}
	for _, row := range observations {
		if _, err := pool.Exec(ctx, `
			insert into legion_observations (project, issue_key, field, value, observed_at)
			values ($1, $2, $3, $4::jsonb, $5)
		`, row.project, row.issue, row.field, row.value, row.at); err != nil {
			t.Fatalf("observe %s %s of %s: %v", row.project, row.field, row.issue, err)
		}
	}
	keys := []string{"LEG-1", "LEG-2", "OTH-1", "LEG-404"}

	read := func(name string, observe func(tx pgx.Tx, p *Population) error) *Population {
		t.Helper()
		population := &Population{Project: "LEG", Issues: map[string]*Issue{}}
		for _, key := range keys {
			population.Issues[key] = newIssue(key)
			population.Keys = append(population.Keys, key)
		}
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("begin %s's transaction: %v", name, err)
		}
		defer tx.Rollback(ctx)
		if err := observe(tx, population); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return population
	}
	want := read("the base's read", func(tx pgx.Tx, p *Population) error {
		return baseReadObservations(ctx, tx, p, "LEG", keys)
	})
	got := read("readObservations", func(tx pgx.Tx, p *Population) error {
		return p.readObservations(ctx, tx, "LEG", keys)
	})

	// The base's marks are the cases the fixture states, so the comparison covers each of them.
	for key, wantText := range map[string]string{
		"LEG-1": "claim.implementer: 2026-10-01T01:30:00Z=\"working\", 2026-10-01T02:30:00Z=\"idle\"\n    " +
			"phase: 2026-10-01T01:00:00Z=\"implementing\", 2026-10-01T02:00:00Z=\"testing\", 2026-10-01T03:00:00Z=\"reviewing\"\n    " +
			"slot: 2026-10-01T02:00:00Z=2, 2026-10-01T04:00:00Z=null",
		"LEG-2": "phase: 2026-10-01T02:00:00Z=\"implementing\", 2026-10-01T04:00:00Z=\"testing\", 2026-10-01T05:00:00Z=\"reviewing\"\n    " +
			"tree: 2026-10-01T01:00:00Z=\"LEG-1\"\n    " +
			"waiting_on: 2026-10-01T03:00:00Z={\"kind\": \"ask\", \"since\": \"2026-10-01T03:00:00Z\"}",
		"OTH-1":   "",
		"LEG-404": "",
	} {
		if text := marksText(want.Issues[key].Observed); text != wantText {
			t.Fatalf("the base's read (%s) answers %s's marks\n    %s\nand the fixture states\n    %s",
				observationsBaseCommit, key, text, wantText)
		}
	}

	for _, key := range keys {
		if gotText, wantText := marksText(got.Issues[key].Observed), marksText(want.Issues[key].Observed); gotText != wantText {
			t.Errorf("readObservations answers %s's marks\n    %s\nand the base's read (%s) answers\n    %s",
				key, gotText, observationsBaseCommit, wantText)
		}
		for field, marks := range want.Issues[key].Observed {
			for index, mark := range marks {
				if held := got.Issues[key].Observed[field]; index >= len(held) || !held[index].At.Equal(mark.At) || held[index].Value != mark.Value {
					t.Errorf("readObservations' mark %d of %s's %s is not the base's %s=%s", index, key, field,
						mark.At.UTC().Format(time.RFC3339Nano), mark.Value)
				}
			}
		}
	}
	t.Logf("both reads answer, mark for mark:\n  LEG-1: %s\n  LEG-2: %s", marksText(got.Issues["LEG-1"].Observed), marksText(got.Issues["LEG-2"].Observed))
}
