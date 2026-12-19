package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// countingQueryer is q with a count of the statements a judgment sends through it, each statement
// of a batch among them.
type countingQueryer struct {
	q          queryer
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

// levelTwoWorkGrowth is how many times the work of a judgment may grow when its document grows
// four times: work in proportion to the statements grows about four times, and work for each pair
// of texts about sixteen.
const levelTwoWorkGrowth = 6

// levelTwoJudgment is what one judgment of a level-two document found: its findings, and the
// statements it sent to the database.
type levelTwoJudgment struct{ findings, statements int }

// String is the judgment as the counted run writes it, which the parent's own must equal.
func (j levelTwoJudgment) String() string {
	return fmt.Sprintf("findings=%d statements=%d", j.findings, j.statements)
}

// judgeLevelTwo judges version 1 of artifact's spec.md under roots, with this test server's one
// origin (testServerURL), counting the statements the judgment sends through q. The test and its
// counted run both judge through it.
func judgeLevelTwo(t *testing.T, q queryer, roots []string, artifact string) levelTwoJudgment {
	t.Helper()
	served := SpecForm{roots: roots, origins: text.ServerOrigins(testServerURL, nil, nil)}
	counter := &countingQueryer{q: q}
	documents := []model.AskApprovalDocument{{ArtifactID: artifact, Name: "spec.md", Version: 1}}
	result, err := served.specFormOf(context.Background(), counter, documents, specform.ActRequest)
	if err != nil {
		t.Fatalf("judge %s: %v", artifact, err)
	}
	return levelTwoJudgment{findings: len(result.refusing()), statements: counter.statements}
}

// A document of the size of level two, 301 statements that all break the form, and the same
// document with every statement clean, is judged in work in proportion to its statements. The
// judgment (specFormOf) of a document of four times as many statements sends as many statements to
// the database, so it reads the database once for the document and not once for each text, and
// its counted work grows less than levelTwoWorkGrowth times (requireLinearCount), so it does no
// counted work for each pair of texts.
// The work is the statements the judgment executes in the API, in the text package and in the
// standard-library helpers countedWalkPackages names (slices, sort, maps, strings, regexp),
// counted in the walks' counted test binary; work under them that holds no statement, an assembly
// scan of strings, or that lies in a package the list leaves out, such as bytes, counts as the one
// call that reaches it. The form's own work table counts its parsing
// (specform.TestTheWorkOfAJudgmentGrowsInProportionToItsText). Each counted run opens the parent's
// settled database without a document service or background workers, and the run that only opens
// its input is subtracted from the run that also judges; no clock decides the result, and a
// minute of a run's life adds a few hundred statements at most to the counted packages
// (packageNoise). The SQL count bounds database work.
// Both sizes stand under the root before either is judged. The race build counts no work, as the
// walks of the list of terms do (raceEnabled): the plain run that api_norace_counted_test makes of
// it does.
// Through the request route, the broken document of 301 statements is refused, and the clean one
// opens.
func TestALevelTwoSizedDocumentIsJudgedInWorkInProportionToItsStatements(t *testing.T) {
	t.Parallel()
	var binary string
	if !raceEnabled {
		binary = countedWalkBinary(t)
	}
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	served := tree.deps.SpecForm
	if !slices.Equal(served.roots, []string{tree.root}) ||
		!reflect.DeepEqual(served.origins, text.ServerOrigins(testServerURL, nil, nil)) {
		t.Fatalf("the server's form must be the one judgeLevelTwo judges with: root %q and only origin %q", tree.root, testServerURL)
	}
	const scale = 4
	sizes := []int{301, scale * 301}
	for _, test := range []struct {
		name, body string
		broken     bool
	}{
		{name: "broken", body: formFaults[0].broken, broken: true},
		{name: "clean", body: "Dispatch shows the person each question."},
	} {
		t.Run(test.name, func(t *testing.T) {
			issues := map[int]formIssue{}
			for _, count := range sizes {
				var spec strings.Builder
				spec.WriteString("# Level two\n")
				for index := 1; index <= count; index++ {
					fmt.Fprintf(&spec, "\n:::requirement{#statement-%d}\n%s\n:::\n", index, test.body)
				}
				issues[count] = createFormIssue(t, tree.handler, tree.root, fmt.Sprintf("Level two sized, %d statements: %s", count, test.name), spec.String())
				awaitSettled(t, tree.database, issues[count].PrimaryArtifactID)
			}
			judged := map[int]levelTwoJudgment{}
			for _, count := range sizes {
				judged[count] = judgeLevelTwo(t, tree.database.Pool, served.roots, issues[count].PrimaryArtifactID)
				if want := map[bool]int{true: count, false: 0}[test.broken]; judged[count].findings != want {
					t.Fatalf("the judgment of %d statements has %d findings, want %d", count, judged[count].findings, want)
				}
			}
			small, large := sizes[0], sizes[1]
			if judged[small].statements == 0 {
				t.Fatal("the judgment sent no statement to the database, so this test counts nothing")
			}
			if judged[large].statements != judged[small].statements {
				t.Errorf("the judgment sent %d statements for %d statements and %d for %d, want the same count",
					judged[large].statements, large, judged[small].statements, small)
			}
			if raceEnabled {
				t.Logf("the judgment sent %d statements at both sizes; the race build counts no work, the plain run does", judged[small].statements)
			} else {
				work := make([]countedWork, len(sizes))
				for i, count := range sizes {
					work[i] = countedWalk(t, binary, levelTwoJudgmentWalk, count, judged[count].String(),
						countedWalkDBEnv+"="+tree.database.Pool.Config().ConnString(),
						countedWalkRootsEnv+"="+strings.Join(served.roots, ","),
						countedJudgmentArtifactEnv+"="+issues[count].PrimaryArtifactID)
				}
				t.Logf("the judgment sent %d statements to the database at both sizes", judged[small].statements)
				requireLinearCount(t, "the judgment", sizes, work)
			}
			want := map[bool]int{true: http.StatusConflict, false: http.StatusCreated}[test.broken]
			if response := requestFormApproval(t, tree.handler, issues[small].PrimaryArtifactID, nil); response.Code != want {
				t.Fatalf("request of %d statements: status=%d, want %d", small, response.Code, want)
			}
		})
	}
}

// A judgment under a root reads the latest approved version of each other covered document under
// that root, for the names of the system that those versions define, in one statement to the
// database: a judgment under a root of 4 approved documents sends as many statements as one under
// a root of 1, and so does one under 7. Each approved document defines one component, and the
// judgment reads the name of each.
func TestAJudgmentReadsTheApprovedDocumentsUnderItsRootInOneStatement(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	served := tree.deps.SpecForm
	approved := 0
	approve := func(count int) {
		for ; approved < count; approved++ {
			spec := fmt.Sprintf("# Components\n\n## Part %d (component `part-%d`)\n\nThe server keeps each issue and each document.\n", approved, approved)
			issue := createFormIssue(t, tree.handler, tree.root, fmt.Sprintf("Approved %d", approved), spec)
			awaitSettled(t, tree.database, issue.PrimaryArtifactID)
			if response := reviewFormDocument(t, tree.handler, issue.PrimaryArtifactID, "approved", ""); response.Code != http.StatusCreated {
				t.Fatalf("approve document %d: status=%d body=%s", approved, response.Code, response.Body.String())
			}
		}
	}
	judged := createFormIssue(t, tree.handler, tree.root, "The judged document",
		"# Spec\n\n:::requirement{#judged}\nDispatch shows the person each question.\n:::\n")
	awaitSettled(t, tree.database, judged.PrimaryArtifactID)
	documents := []model.AskApprovalDocument{{ArtifactID: judged.PrimaryArtifactID, Name: "spec.md", Version: 1}}
	sent := map[int]int{}
	for _, count := range []int{1, 4, 7} {
		approve(count)
		read, err := served.approvedSpecTexts(context.Background(), tree.database.Pool, tree.root)
		if err != nil {
			t.Fatalf("read the approved documents under a root of %d: %v", count, err)
		}
		if names := read.systemNames(map[string]bool{judged.PrimaryArtifactID: true}); len(names) != count {
			t.Fatalf("under a root of %d approved documents the judgment read the names %q, want %d", count, names, count)
		}
		counter := &countingQueryer{q: tree.database.Pool}
		if _, err := served.specFormOf(context.Background(), counter, documents, specform.ActRequest); err != nil {
			t.Fatalf("judge under a root of %d approved documents: %v", count, err)
		}
		sent[count] = counter.statements
	}
	t.Logf("statements sent for 1, 4 and 7 approved documents: %v", sent)
	if sent[4] != sent[1] || sent[7] != sent[1] {
		t.Errorf("the judgment sent %v statements for 1, 4 and 7 approved documents under its root, want one count for all three", sent)
	}
}
