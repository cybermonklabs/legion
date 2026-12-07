package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSeedTextChecksThePreparedPointersAndChecksAlone(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := context.Background()
	if _, err := service.store.Pool.Exec(ctx, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		select issue_key, issue_key, id, 'c1', 1, 'digest', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}'
		from artifacts where id = $1
	`, artifactID); err != nil {
		t.Fatalf("record a result against c1: %v", err)
	}
	pointerText := ciCheckOf("c1", missingSeedPointer)
	checkText := ciCheckOf("c1", ciCheckKept)
	trace := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, service.store.Pool, trace, nil)
	for _, row := range []struct {
		name, markdown string
		clear          func(*PreparedSeed)
		want           error
		wantReads      int
	}{
		{"pointer list emptied", pointerText, func(seed *PreparedSeed) { seed.introducedPointers = nil }, nil, 0},
		{"missing pointer target", pointerText, nil, pmdoc.ErrBlockPointer, 1},
		{"check list emptied", checkText, func(seed *PreparedSeed) { seed.checks = nil }, nil, 0},
		{"recorded check result", checkText, nil, &ErrInvalidCICheck{BlockID: "c1", Attribute: "ci_check", Value: "go-test", Rule: ciCheckRuleRecorded}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed := mustPrepareSeed(t, row.markdown)
			if row.clear != nil {
				row.clear(&seed)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the seed transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			before := len(trace.Statements())
			_, err = service.SeedText(joined, artifactID, seed, model.Actor{Kind: "user", ID: "alice"})
			switch want := row.want.(type) {
			case *ErrInvalidCICheck:
				var got *ErrInvalidCICheck
				if !errors.As(err, &got) || *got != *want {
					t.Fatalf("seed text = %v, want %v", err, want)
				}
			default:
				if !errors.Is(err, want) {
					t.Fatalf("seed text = %v, want %v", err, want)
				}
			}
			var reads int
			for _, sql := range trace.Statements()[before:] {
				if strings.Contains(sql, "from document_blocks d join artifacts") || strings.Contains(sql, "select exists(select 1 from check_results") {
					reads++
				}
			}
			if reads != row.wantReads {
				t.Fatalf("seed made %d pointer-target or check-result reads, want %d", reads, row.wantReads)
			}
		})
	}
}
