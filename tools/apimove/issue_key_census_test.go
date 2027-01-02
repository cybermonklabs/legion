package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	censusFixtureAPIPath = "example.com/fixture/internal/dispatch/api"
	censusFixtureFile    = "testdata/issue_key_census/issues.txt"
)

func TestRewriteIssueKeyCensusUsesTypedPlacements(t *testing.T) {
	t.Parallel()
	rw := censusFixtureRewriter(t)
	root := censusFixtureRoot(t)
	const original = "\r\n\tapi.request\t key  issue \r\napi.retained\u2003field\t none\npath /{issue} issue\r\napi.privateRequest\tname none"
	const expected = "\r\n\tcore.Request\t key  issue \r\napi.retained\u2003field\t none\npath /{issue} issue\r\ngithub.privateRequest\tname none"
	path := writeCensusFixture(t, root, censusFixtureFile, original)
	second := writeCensusFixture(t, root, "testdata/issue_key_census/posts.txt", "api.request body none any JSON value; holds no issue key\n")
	unmoved := writeCensusFixture(t, root, "testdata/issue_key_census/search.txt", "api.retained query none\n")

	out, err := rw.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out[path]); got != expected {
		t.Errorf("staged census = %q, want %q", got, expected)
	}
	if got, want := string(out[second]), "core.Request body none any JSON value; holds no issue key\n"; got != want {
		t.Errorf("staged second file = %q, want %q", got, want)
	}
	if content, staged := out[unmoved]; staged {
		t.Errorf("a file whose types stay is staged as %q", content)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != original {
		t.Errorf("census on disk = %q, %v, want original bytes", got, err)
	}
}

func TestRewriteIssueKeyCensusPreservesDeclaredExistingKeys(t *testing.T) {
	t.Parallel()
	rw := censusFixtureRewriter(t)
	root := censusFixtureRoot(t)
	writeCensusFixture(t, root, "core/existing.go", "package core\ntype AlreadyMoved struct{}\n")
	writeCensusFixture(t, root, "github/existing.go", "package github\ntype privateBody struct{}\n")
	writeCensusFixture(t, root, "../../../dispatchwire/report/report.go", "package report\ntype Binding struct{}\ntype Submission struct{}\n")
	writeCensusFixture(t, root, "../../cipher/wire/wire.go", "package wire\ntype MachineLookupRequest struct{}\n")
	writeCensusFixture(t, root, "../asks/routes/routes.go", "package routes\ntype AnswerAgreementInput struct{}\n")
	writeCensusFixture(t, root, "../../../dispatchwire/issues/state.go", "package issues\ntype StateInput struct{}\n")
	const existing = "core.AlreadyMoved field none\ngithub.privateBody key issue\nreport.Binding key issue\nreport.Submission binding none\nwire.MachineLookupRequest field none\nroutes.AnswerAgreementInput key none\nissues.StateInput actor.act.agent none\n"
	path := writeCensusFixture(t, root, censusFixtureFile, existing+"api.request key issue\n")

	out, err := rw.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out[path]); got != existing+"core.Request key issue\n" {
		t.Fatalf("staged census = %q, want existing keys and the typed move", got)
	}
	if err := out.apply(); err != nil {
		t.Fatal(err)
	}
	p, fset := loadMoveFixture(t, censusFixtureAPIPath, "package api\ntype retained struct{}\n")
	rerun, err := newRewrite(p, fset, map[*decl]string{moveFixtureDecl(t, p, "retained"): "api"})
	if err != nil {
		t.Fatal(err)
	}
	out, err = rerun.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	if content, staged := out[path]; staged {
		t.Errorf("unchanged census staged as %q", content)
	}
}

func TestRewriteIssueKeyCensusRefusesInvalidRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, row, want string }{
		{"unknown key", "api.PlantedUnknown field none", "api.PlantedUnknown"},
		{"unknown subject key", "core.PlantedUnknown field none", "core.PlantedUnknown"},
		{"new key without existing declaration", "core.Request other none", "core.Request"},
		{"stale root key", "api.AlreadyMoved field none", "api.AlreadyMoved"},
		{"non-type declaration", "core.NotAType field none", "core.NotAType"},
		{"type alias", "core.Alias field none", "core.Alias"},
		{"test-only declaration", "core.OnlyTest field none", "core.OnlyTest"},
		{"excluded declaration", "core.OnlyIgnored field none", "core.OnlyIgnored"},
		{"unknown subject wire key", "issues.PlantedUnknown field none", "issues.PlantedUnknown"},
		{"malformed classification", "api.retained field maybe", "issue|none"},
		{"duplicate row", "api.request key none", "core.Request key"},
		{"comment", "# api.request key issue", "issue|none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rw := censusFixtureRewriter(t)
			root := censusFixtureRoot(t)
			writeCensusFixture(t, root, "core/existing.go", "package core\ntype AlreadyMoved struct{}\ntype Alias = AlreadyMoved\nvar NotAType int\n")
			writeCensusFixture(t, root, "core/existing_test.go", "package core\ntype OnlyTest struct{}\n")
			writeCensusFixture(t, root, "core/ignored.go", "//go:build ignore\n\npackage core\ntype OnlyIgnored struct{}\n")
			writeCensusFixture(t, root, "../../../dispatchwire/issues/state.go", "package issues\ntype StateInput struct{}\n")
			writeCensusFixture(t, root, censusFixtureFile, "api.request key issue\n"+tc.row+"\n")

			out, err := rw.prepare(root)
			if err == nil || !strings.Contains(err.Error(), "issues.txt:2:") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("prepare error = %v, want census line 2 and %q", err, tc.want)
			}
			if out != nil {
				t.Errorf("prepare returned %d changes after refusing the census", len(out))
			}
		})
	}
}

func TestRewriteIssueKeyCensusRewritesEachFileOfTheFolder(t *testing.T) {
	t.Parallel()
	rw := censusFixtureRewriter(t)
	root := censusFixtureRoot(t)
	issues := writeCensusFixture(t, root, "testdata/issue_key_census/issues.txt", "api.request key issue\n")
	github := writeCensusFixture(t, root, "testdata/issue_key_census/github.txt", "api.privateRequest name none\n")
	kept := writeCensusFixture(t, root, "testdata/issue_key_census/kept.txt", "api.retained field none\n")
	linked := filepath.Join(filepath.Dir(issues), "linked.txt")
	if err := os.Symlink(writeCensusFixture(t, root, "elsewhere.txt", "api.request other issue\n"), linked); err != nil {
		t.Fatal(err)
	}

	out, err := rw.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{issues: "core.Request key issue\n", github: "github.privateRequest name none\n"} {
		if got := string(out[path]); got != want {
			t.Errorf("staged %s = %q, want %q", filepath.Base(path), got, want)
		}
	}
	if _, changed := out[kept]; changed {
		t.Errorf("staged kept.txt, whose row names a type that stays")
	}
	if _, changed := out[linked]; changed {
		t.Errorf("staged linked.txt, a link to a file outside the folder")
	}
}

func TestRewriteIssueKeyCensusRefusesASubjectAndWireTypeOfOneName(t *testing.T) {
	t.Parallel()
	rw := censusFixtureRewriter(t)
	root := censusFixtureRoot(t)
	writeCensusFixture(t, root, "issues/state.go", "package issues\ntype StateInput struct{}\n")
	writeCensusFixture(t, root, "../../../dispatchwire/issues/state.go", "package issues\ntype StateInput struct{}\n")
	writeCensusFixture(t, root, censusFixtureFile, "api.request key issue\nissues.StateInput field none\n")

	out, err := rw.prepare(root)
	if err == nil || !strings.Contains(err.Error(), "issues.txt:2:") || !strings.Contains(err.Error(), "issues.StateInput has multiple declarations") {
		t.Fatalf("prepare error = %v, want census line 2 and the two declarations of issues.StateInput", err)
	}
	if out != nil {
		t.Errorf("prepare returned %d changes after refusing the census", len(out))
	}
}

// Census rows also name request types of internal/dispatch/issues and
// internal/dispatch/workflowstore, which stand beside the API.
func TestRewriteIssueKeyCensusKnowsThePackagesBesideTheAPI(t *testing.T) {
	t.Parallel()
	rw := censusFixtureRewriter(t)
	root := censusFixtureRoot(t)
	writeCensusFixture(t, root, "../issues/fold.go", "package issues\ntype FoldInput struct{}\ntype Shared struct{}\n")
	writeCensusFixture(t, root, "issues/shared.go", "package issues\ntype Shared struct{}\n")
	writeCensusFixture(t, root, "../workflowstore/attempt.go", "package workflowstore\ntype AttemptInput struct{}\n")
	const census = "issues.FoldInput key issue\nworkflowstore.AttemptInput issue issue\n"
	path := writeCensusFixture(t, root, censusFixtureFile, census)

	out, err := rw.prepare(root)
	if err != nil {
		t.Fatalf("prepare: %v (issues.Shared is declared twice, but no row names it)", err)
	}
	if staged, changed := out[path]; changed {
		t.Errorf("staged census = %q, want the rows of types that stay where they are left alone", staged)
	}
}

func TestRewriteIssueKeyCensusRefusesAWrongFolder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, declared string
		files          map[string]string
		want           []string
	}{
		{"a type that moves onto a declared one", "Request", map[string]string{"asks.txt": "api.request first issue\n", "posts.txt": "core.Request second none\n"}, []string{"asks.txt:1:", "api.request", "core.Request"}},
		{"one row in two files", "Existing", map[string]string{"asks.txt": "api.request key issue\n", "posts.txt": "path /{issue} issue\napi.request key none\n"}, []string{"posts.txt:2:", "core.Request key", "asks.txt:1"}},
		{"no file", "Existing", nil, []string{"no .txt file", "issue_key_census"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rw := censusFixtureRewriter(t)
			root := censusFixtureRoot(t)
			writeCensusFixture(t, root, "core/existing.go", "package core\ntype "+tc.declared+" struct{}\n")
			for name, rows := range tc.files {
				writeCensusFixture(t, root, "testdata/issue_key_census/"+name, rows)
			}

			_, err := rw.prepare(root)
			if err == nil || slices.ContainsFunc(tc.want, func(part string) bool { return !strings.Contains(err.Error(), part) }) {
				t.Fatalf("prepare error = %v, want one that holds %q", err, tc.want)
			}
		})
	}
}

func censusFixtureRewriter(t *testing.T) *rewriter {
	t.Helper()
	const source = `package api

type request struct{}
type retained struct{}
type privateRequest struct{}

func MakeRequest() request { return request{} }
`
	p, fset := loadMoveFixture(t, censusFixtureAPIPath, source)
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "request"):        "core",
		moveFixtureDecl(t, p, "retained"):       "api",
		moveFixtureDecl(t, p, "privateRequest"): "github",
		moveFixtureDecl(t, p, "MakeRequest"):    "api",
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	return rw
}

func censusFixtureRoot(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "checkout [1]", "internal", "dispatch", "api")
}

func writeCensusFixture(t *testing.T, root, relativePath, content string) string {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
