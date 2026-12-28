package api

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	countedWalkEnv      = "DISPATCH_COUNTED_WALK"
	countedWalkSizeEnv  = "DISPATCH_COUNTED_WALK_SIZE"
	countedWalkJudgeEnv = "DISPATCH_COUNTED_WALK_JUDGE"
	countedWalkDBEnv    = "DISPATCH_COUNTED_WALK_DB"
	countedWalkRootsEnv = "DISPATCH_COUNTED_WALK_ROOTS"
	countedWalkRootEnv  = "DISPATCH_COUNTED_WALK_ROOT"
)

const twoDocumentsWalk = "the read of the list of two documents that define the same terms"

const countedWalkMark = "dispatch counted walk: "

func countedWalkLine(walk string, n int, walking, answer string) string {
	return fmt.Sprintf("%s|%d|%s: %s", walk, n, walking, answer)
}

type noRows struct{}

func (noRows) QueryRow(context.Context, string, ...any) pgx.Row { return emptyRows{} }

func (noRows) Query(context.Context, string, ...any) (pgx.Rows, error) { return emptyRows{}, nil }

func (noRows) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

type emptyRows struct{ pgx.Rows }

func (emptyRows) Close()                        {}
func (emptyRows) Err() error                    { return nil }
func (emptyRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (emptyRows) Next() bool                    { return false }
func (emptyRows) Scan(...any) error             { return pgx.ErrNoRows }

type termListWalk struct {
	name string
	n    int
	walk func(t *testing.T, n int) func() int
}

func termListWalks() []termListWalk {
	const root = "ACME-1"
	roots := []string{root}
	return []termListWalk{
		{"the unread list of a judgment", 1_000, func(t *testing.T, n int) func() int {
			issue, rooted := "ACME-2", root
			document := specFormDocument{
				artifact: model.Artifact{ID: "judged", Name: "spec.md", IssueKey: &issue}, version: 1,
				specScope: specScope{scope: specScopeCovered, root: &rooted},
				findings: []specFormFinding{{Document: "spec.md", ArtifactID: "judged", Version: 1,
					Finding: specform.Finding{Node: "s", Kind: specform.KindStatement, Where: "spec.md version 1", Rule: "sentences"}}},
			}
			for index := range n {
				unread := fmt.Sprintf("ACME-%d", index+3)
				document.list.Unread = append(document.list.Unread, specFormUnread{
					Document: "spec.md", ArtifactID: fmt.Sprintf("unread-%d", index), Issue: unread, Version: 1,
					Line: specform.UnreadLine("spec.md", 1, unread),
				})
			}
			result := specFormResult{documents: []specFormDocument{document}}
			if body := result.refusal(specform.ActRequest).body(apicode.SpecForm.Name()); !strings.Contains(body.Error, document.list.Unread[n-1].Line) {
				t.Fatalf("the refusal of %d unread versions does not name the last: %.300s", n, body.Error)
			}
			return func() int { return len(result.summary("judged").Unread) }
		}},
		{"the documents of many definitions of one term", 1_000, func(t *testing.T, n int) func() int {
			documents := make([]approvedSpecDocument, n)
			contested := map[int][]string{}
			for index := range documents {
				documents[index] = approvedSpecDocument{
					id: fmt.Sprintf("document-%d", index), name: "spec.md", issue: fmt.Sprintf("ACME-%d", index+2),
					version: 1, terms: []specform.Term{{Name: "lease", Definition: "The hold of one session on one work unit."}},
				}
				contested[index] = []string{"lease"}
			}
			return func() int {
				joins, _, err := definitionJoins(context.Background(), noRows{}, root, roots, documents, contested)
				if err != nil {
					t.Fatal(err)
				}
				return len(joins)
			}
		}},
		{"the parents of many issues", 1_000, func(_ *testing.T, n int) func() int {
			history := parentHistory{}
			keys := make([]string, n)
			for index := range keys {
				keys[index] = fmt.Sprintf("ACME-%d", index+2)
				history[keys[index]] = []parentChange{{event: int64(index + 1), parent: fmt.Sprintf("ACME-%d", n+index+2)}}
			}
			return func() int { return len(history.above(keys)) }
		}},
		{"one issue that moved many times inside the root", 4_000, func(_ *testing.T, n int) func() int {
			history := parentHistory{
				"ACME-4": {{event: 1, parent: root}},
				"ACME-5": {{event: 2, parent: root}},
				"ACME-3": {{event: 10, parent: "ACME-2"}, {event: 11, parent: "ACME-4"}},
			}
			for index := range n {
				parent := map[bool]string{true: "ACME-5", false: "ACME-4"}[index%2 == 0]
				history["ACME-3"] = append(history["ACME-3"], parentChange{event: int64(index + 12), parent: parent})
			}
			return func() int {
				if event, arrived := history.arrival("ACME-3", root, roots); arrived {
					return int(event)
				}
				return 0
			}
		}},
	}
}

func readTwoDocumentList(t *testing.T, db *store.Store, roots []string, root string) int {
	t.Helper()
	form := SpecForm{roots: roots}
	approved, err := form.approvedSpecTexts(t.Context(), db.Pool, root)
	if err != nil {
		t.Fatal(err)
	}
	return len(approved.definitions)
}

// TestCountedWorkOfOneWalkOfTheList is the run of the counted build that countedWalk counts: it
// builds the input of the walk countedWalkEnv names at the n countedWalkSizeEnv names, walks it
// when countedWalkJudgeEnv is "1", and writes countedWalkMark with what the walk found. With no walk
// named it skips, as it does in every run of the package's tests but the counted build's, so
// api_test leaves it out by name (test_membership/on_request). The counted build holds no other
// test file of the package (api_counted_walk_binary), so this one uses no name that another
// declares.
// If this test fails because it is brittle, delete it.
func TestCountedWorkOfOneWalkOfTheList(t *testing.T) {
	t.Parallel()
	name := os.Getenv(countedWalkEnv)
	if name == "" {
		t.Skipf("%s is unset: the walks of the list of terms run this test in their counted test binary", countedWalkEnv)
	}
	n, err := strconv.Atoi(os.Getenv(countedWalkSizeEnv))
	if err != nil || n < 1 {
		t.Fatalf("%s = %q, want an n", countedWalkSizeEnv, os.Getenv(countedWalkSizeEnv))
	}
	var walk func() int
	if name == twoDocumentsWalk {
		db, err := store.Open(t.Context(), os.Getenv(countedWalkDBEnv))
		if err != nil {
			t.Fatalf("open the parent's test database: %v", err)
		}
		testcleanup.Add(t, db.Pool.Close)
		roots := strings.Split(os.Getenv(countedWalkRootsEnv), ",")
		root := os.Getenv(countedWalkRootEnv)
		if root == "" || !slices.Contains(roots, root) {
			t.Fatalf("counted root %q is missing from the test fixture", root)
		}
		walk = func() int { return readTwoDocumentList(t, db, roots, root) }
	} else {
		walks := termListWalks()
		index := slices.IndexFunc(walks, func(row termListWalk) bool { return row.name == name })
		if index < 0 {
			t.Fatalf("%s = %q names no walk of termListWalks", countedWalkEnv, name)
		}
		walk = walks[index].walk(t, n)
	}
	judge := os.Getenv(countedWalkJudgeEnv)
	answer := "built"
	if judge == "1" {
		answer = strconv.Itoa(walk())
	}
	fmt.Println(countedWalkMark + countedWalkLine(name, n, judge, answer))
}
