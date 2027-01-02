//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestCheckBlockIgnoresOnlyTheBranchesAttribute(t *testing.T) {
	t.Parallel()
	const before = `:::check{#k1 run="env branches='before' go test ./..." branches="work"}` + "\nRun with branches=before.\n:::"
	for _, row := range []struct {
		name, after string
		equal       bool
	}{
		{"branches only", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=before.\n:::", true},
		{"attribute value", `:::check{#k1 run="env branches='after' go test ./..."}` + "\nRun with branches=before.\n:::", false},
		{"body text", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=after.\n:::", false},
		{"malformed block", `:::check{#k1 run="env branches='before' go test ./..."` + "\nRun with branches=before.\n:::", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := checkkit.EqualCheckWordsForTest(before, row.after); got != row.equal {
				t.Errorf("equalCheckWords = %t, want %t", got, row.equal)
			}
		})
	}
}

func TestAHistoricalCheckTextReadErrorDoesNotBecomeAComparison(t *testing.T) {
	t.Parallel()
	check := &displaymodel.CheckBlock{ArtifactID: "a", BlockID: "k1", Version: 2, SHA256: "digest-2"}
	result := &displaymodel.CheckResult{CheckVersion: 1, CheckSHA256: "digest-1"}
	readFailure := errors.New("historical check text read failed")
	q := &checkWordsQueryer{historicalError: readFailure}
	var memo checkkit.CheckWordsMemoForTest
	moved, err := checkkit.CheckWordsMemoCheckWordsMovedForTest(&memo, t.Context(), q, check, result)
	if !errors.Is(err, readFailure) {
		t.Fatalf("moved %t, error %v; want the historical read error", moved, err)
	}
	q.historicalError = nil
	moved, err = checkkit.CheckWordsMemoCheckWordsMovedForTest(&memo, t.Context(), q, check, result)
	if err != nil || moved {
		t.Fatalf("after retry: moved %t, error %v; want false and no error", moved, err)
	}
}

type checkWordsQueryer struct {
	store.Queryer
	historicalError error
}

func (q *checkWordsQueryer) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	const body = "\nThe server builds.\n:::"
	blocks, versions := args[1].([]string), args[2].([]int32)
	if len(blocks) != 1 || len(versions) != 1 {
		return nil, errors.New("unexpected number of check versions")
	}
	rows := &checkWordsRows{block: blocks[0], version: int(versions[0])}
	switch rows.version {
	case 1:
		if q.historicalError != nil {
			return nil, q.historicalError
		}
		rows.text = `:::check{#k1 run="go test ./..."}` + body
	case 2:
		rows.text = `:::check{#k1 run="go test ./..." branches="work"}` + body
	default:
		return nil, errors.New("unexpected check version")
	}
	return rows, nil
}

type checkWordsRows struct {
	pgx.Rows
	block   string
	version int
	text    string
	read    bool
}

func (*checkWordsRows) Close()                        {}
func (*checkWordsRows) Err() error                    { return nil }
func (*checkWordsRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }

func (r *checkWordsRows) Next() bool {
	first := !r.read
	r.read = true
	return first
}

func (r *checkWordsRows) Scan(into ...any) error {
	*into[0].(*string), *into[1].(*int), *into[2].(*string) = r.block, r.version, r.text
	return nil
}
