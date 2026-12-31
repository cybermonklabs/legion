//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type countingQueryer struct {
	q          core.QueryerForTest
	statements int
}

func (c *countingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.statements++
	return c.q.QueryRow(ctx, sql, args...)
}

func (c *countingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	return c.q.Query(ctx, sql, args...)
}

func (c *countingQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	c.statements += batch.Len()
	return c.q.SendBatch(ctx, batch)
}

func (c *countingQueryer) WithOwnerReads(ctx context.Context, rule store.OwnerRule, fn func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, c.q, rule, func(q store.Queryer) error {
		return fn(countingOwnerReads{Queryer: q, counter: c})
	})
}

type countingOwnerReads struct {
	store.Queryer
	counter *countingQueryer
}

func (c countingOwnerReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.counter.statements++
	return c.Queryer.Query(ctx, sql, args...)
}

func (c countingOwnerReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.counter.statements++
	return c.Queryer.QueryRow(ctx, sql, args...)
}

func TestALevelTwoSizedDocumentIsJudgedInWorkInProportionToItsStatements(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	served := tree.Deps.SpecForm
	const scale = 4
	sizes := []int{301, scale * 301}
	for _, test := range []struct {
		name, body string
		broken     bool
	}{
		{name: "broken", body: testserver.FormFaults[0].Broken, broken: true},
		{name: "clean", body: "Dispatch shows the person each question."},
	} {
		t.Run(test.name, func(t *testing.T) {
			issues := map[int]apitest.FormIssue{}
			for _, count := range sizes {
				var spec strings.Builder
				spec.WriteString("# Level two\n")
				for index := 1; index <= count; index++ {
					fmt.Fprintf(&spec, "\n:::requirement{#statement-%d}\n%s\n:::\n", index, test.body)
				}
				issues[count] = apitest.CreateFormIssue(t, tree.Handler, tree.Root, fmt.Sprintf("Level two sized, %d statements: %s", count, test.name), spec.String())
				testserver.AwaitSettled(t, tree.Database, issues[count].PrimaryArtifactID)
			}
			statements := map[int]int{}
			judge := func(count int) {
				documents := []model.AskApprovalDocument{{ArtifactID: issues[count].PrimaryArtifactID, Name: "spec.md", Version: 1}}
				counter := &countingQueryer{q: tree.Database.Pool}
				result, err := core.SpecFormSpecFormOfForTest(served, core.AsServerForTest(context.Background()), counter, core.TermsUnheld(), documents, specform.ActRequest)
				if err != nil {
					t.Fatalf("judge %d statements: %v", count, err)
				}
				if found, want := len(core.SpecFormResultRefusingForTest(result)), map[bool]int{true: count, false: 0}[test.broken]; found != want {
					t.Fatalf("the judgment of %d statements has %d findings, want %d", count, found, want)
				}
				statements[count] = counter.statements
			}
			small, large := sizes[0], sizes[1]
			judge(small)
			judge(large)
			if statements[small] == 0 {
				t.Fatal("the judgment sent no statement to the database, so this test counts nothing")
			}
			if statements[large] != statements[small] {
				t.Errorf("the judgment sent %d statements for %d statements and %d for %d, want the same count",
					statements[large], large, statements[small], small)
			}
			want := map[bool]int{true: http.StatusConflict, false: http.StatusCreated}[test.broken]
			if response := apitest.RequestFormApproval(t, tree.Handler, issues[small].PrimaryArtifactID, nil); response.Code != want {
				t.Fatalf("request of %d statements: status=%d, want %d", small, response.Code, want)
			}
		})
	}
}

func TestAJudgmentReadsTheApprovedDocumentsUnderItsRootInOneStatement(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	served := tree.Deps.SpecForm
	approved := 0
	approve := func(count int) {
		for ; approved < count; approved++ {
			spec := fmt.Sprintf("# Components\n\n## Part %d (component `part-%d`)\n\nThe server keeps each issue and each document.\n", approved, approved)
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, fmt.Sprintf("Approved %d", approved), spec)
			testserver.AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
			if response := apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", ""); response.Code != http.StatusCreated {
				t.Fatalf("approve document %d: status=%d body=%s", approved, response.Code, response.Body.String())
			}
		}
	}
	judged := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The judged document",
		"# Spec\n\n:::requirement{#judged}\nDispatch shows the person each question.\n:::\n")
	testserver.AwaitSettled(t, tree.Database, judged.PrimaryArtifactID)
	documents := []model.AskApprovalDocument{{ArtifactID: judged.PrimaryArtifactID, Name: "spec.md", Version: 1}}
	sent := map[int]int{}
	for _, count := range []int{1, 4, 7} {
		approve(count)
		read, err := core.SpecFormApprovedSpecTextsForTest(served, context.Background(), tree.Database.Pool, tree.Root)
		if err != nil {
			t.Fatalf("read the approved documents under a root of %d: %v", count, err)
		}
		if names := core.ApprovedSpecSystemNamesForTest(read, map[string]bool{judged.PrimaryArtifactID: true}); len(names) != count {
			t.Fatalf("under a root of %d approved documents the judgment read the names %q, want %d", count, names, count)
		}
		counter := &countingQueryer{q: tree.Database.Pool}
		if _, err := core.SpecFormSpecFormOfForTest(served, core.AsServerForTest(context.Background()), counter, core.TermsUnheld(), documents, specform.ActRequest); err != nil {
			t.Fatalf("judge under a root of %d approved documents: %v", count, err)
		}
		sent[count] = counter.statements
	}
	t.Logf("statements sent for 1, 4 and 7 approved documents: %v", sent)
	if sent[4] != sent[1] || sent[7] != sent[1] {
		t.Errorf("the judgment sent %v statements for 1, 4 and 7 approved documents under its root, want one count for all three", sent)
	}
}
