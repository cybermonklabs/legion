package embedqueue

import (
	"bytes"
	"flag"
	"os"
	"testing"
)

// updateCoverageStatementGolden is this package's one -update flag: a test binary takes one flag
// of a name, and TestMainCoverageStatementGolden alone writes a file the repository commits,
// testdata/main_coverage_read_statement.sql.
var updateCoverageStatementGolden = flag.Bool("update", false, "rewrite testdata/main_coverage_read_statement.sql from coverageReadStatement")

// mainCoverageReadStatementGolden is coverageReadStatement's golden, from this package's
// directory. It is not testdata/main_coverage_query.sql, the frozen oracle of INFRA-4241
// (mainCoverageQuery), which is never written again.
const mainCoverageReadStatementGolden = "testdata/main_coverage_read_statement.sql"

// TestMainCoverageStatementGolden holds coverageReadStatement, the coverage route's one
// statement, to testdata/main_coverage_read_statement.sql byte for byte.
//
// The golden is main's text: it was captured at the branch's first commit of
// dispatch://INFRA-5538, whose tree is main with this test alone, so the tests that count a
// vector set of the new store can show that the embeddings store's coverage statement is still
// main's. After each merge of main that changes the coverage statement, it is captured again from
// main's tip in a separate checkout (under $TMPDIR) holding this test alone, and committed with
// the merge's follow-up; it is never written from a tree that holds this branch's other changes.
// -update writes it:
// `cd packages/envoy && go test -count=1 -run '^TestMainCoverageStatementGolden$' ./internal/dispatch/embedqueue/ -update`.
func TestMainCoverageStatementGolden(t *testing.T) {
	t.Parallel()
	const rewrite = "`cd packages/envoy && go test -count=1 -run '^TestMainCoverageStatementGolden$' ./internal/dispatch/embedqueue/ -update` in a checkout of main holding this test alone"
	got := []byte(coverageReadStatement)
	if *updateCoverageStatementGolden {
		if err := os.WriteFile(mainCoverageReadStatementGolden, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", mainCoverageReadStatementGolden)
		return
	}
	want, err := os.ReadFile(mainCoverageReadStatementGolden)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", mainCoverageReadStatementGolden, rewrite, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is not coverageReadStatement as this tree builds it; when main's statement changed, capture it again with %s. "+
			"The statement is:\n%s", mainCoverageReadStatementGolden, rewrite, got)
	}
}
