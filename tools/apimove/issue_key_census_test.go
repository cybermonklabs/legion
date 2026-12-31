package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const censusFixtureAPIPath = "example.com/fixture/internal/dispatch/api"

func TestRewriteIssueKeyCensusUsesTypedPlacements(t *testing.T) {
	t.Parallel()
	rw := censusFixtureRewriter(t)
	root := censusFixtureRoot(t)
	const original = "  # api.request stays in comments\r\n\r\n\tapi.request\t key  issue \r\napi.retained\u2003field\t none\npath /{issue} issue\r\napi.privateRequest\tname none"
	const expected = "  # api.request stays in comments\r\n\r\n\tcore.Request\t key  issue \r\napi.retained\u2003field\t none\npath /{issue} issue\r\ngithub.privateRequest\tname none"
	path := writeCensusFixture(t, root, "testdata/issue_key_census.txt", original)

	out, err := rw.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out[path]); got != expected {
		t.Errorf("staged census = %q, want %q", got, expected)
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
	const existing = "core.AlreadyMoved field none\ngithub.privateBody key issue\nreport.Binding key issue\nreport.Submission binding none\nwire.MachineLookupRequest field none\n"
	path := writeCensusFixture(t, root, "testdata/issue_key_census.txt", existing+"api.request key issue\n")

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
		{"unknown package", "other.Body field none", "other.Body"},
		{"new key without existing declaration", "core.Request other none", "core.Request"},
		{"stale root key", "api.AlreadyMoved field none", "api.AlreadyMoved"},
		{"non-type declaration", "core.NotAType field none", "core.NotAType"},
		{"type alias", "core.Alias field none", "core.Alias"},
		{"test-only declaration", "core.OnlyTest field none", "core.OnlyTest"},
		{"excluded declaration", "core.OnlyIgnored field none", "core.OnlyIgnored"},
		{"unknown external key", "report.PlantedUnknown field none", "report.PlantedUnknown"},
		{"malformed classification", "api.retained field maybe", "issue|none"},
		{"duplicate row", "api.request key none", "core.Request key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rw := censusFixtureRewriter(t)
			root := censusFixtureRoot(t)
			writeCensusFixture(t, root, "core/existing.go", "package core\ntype AlreadyMoved struct{}\ntype Alias = AlreadyMoved\nvar NotAType int\n")
			writeCensusFixture(t, root, "core/existing_test.go", "package core\ntype OnlyTest struct{}\n")
			writeCensusFixture(t, root, "core/ignored.go", "//go:build ignore\n\npackage core\ntype OnlyIgnored struct{}\n")
			writeCensusFixture(t, root, "other/other.go", "package other\ntype Body struct{}\n")
			writeCensusFixture(t, root, "../../../dispatchwire/report/report.go", "package report\ntype Binding struct{}\n")
			writeCensusFixture(t, root, "testdata/issue_key_census.txt", "api.request key issue\n"+tc.row+"\n")

			out, err := rw.prepare(root)
			if err == nil || !strings.Contains(err.Error(), "issue_key_census.txt:2:") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("prepare error = %v, want census line 2 and %q", err, tc.want)
			}
			if out != nil {
				t.Errorf("prepare returned %d changes after refusing the census", len(out))
			}
		})
	}
}

func TestRewriteIssueKeyCensusRefusesDestinationCollision(t *testing.T) {
	t.Parallel()
	rw := censusFixtureRewriter(t)
	root := censusFixtureRoot(t)
	writeCensusFixture(t, root, "core/existing.go", "package core\ntype Request struct{}\n")
	writeCensusFixture(t, root, "testdata/issue_key_census.txt", "api.request first issue\ncore.Request second none\n")

	_, err := rw.prepare(root)
	if err == nil || !strings.Contains(err.Error(), "api.request") || !strings.Contains(err.Error(), "core.Request") {
		t.Fatalf("prepare error = %v, want collision between api.request and core.Request", err)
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
	return filepath.Join(t.TempDir(), "internal", "dispatch", "api")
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
