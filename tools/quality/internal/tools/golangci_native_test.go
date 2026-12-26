package tools

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestIntegrationGolangciTaggedInventoryAndFindings(t *testing.T) {
	requireTools(t, "go", "sh")
	for _, dir := range []string{"HOME", "GOPATH", "GOCACHE", "GOMODCACHE"} {
		t.Setenv(dir, t.TempDir())
	}
	t.Setenv("GOENV", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-tags=othertag")
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"go.mod":             "module fixture\n\ngo 1.24\n",
		"config.yml":         "version: \"2\"\nrun:\n  relative-path-mode: wd\nlinters:\n  default: none\n  enable: [unused]\nissues:\n  max-issues-per-linter: 0\n  max-same-issues: 0\n  uniq-by-line: false\n",
		"pkg/plain.go":       "package pkg\nfunc plain() {} // finding\nfunc second() {} // finding\n",
		"pkg/default.go":     "//go:build !twobuild\n\npackage pkg\nfunc defaultOnly() {} // finding\n",
		"pkg/tagged_test.go": "//go:build twobuild\n\npackage pkg\nfunc taggedOnly() {} // finding\n",
		"pkg/other_test.go":  "//go:build othertag\n\npackage pkg\nfunc otherOnly() {} // finding\n",
	})
	lint := `#!/bin/sh
[ -z "$GOFLAGS" ] || exit 91
tags=
report=
pattern=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --build-tags) tags=$2; shift;;
    --output.json.path) report=$2; shift;;
    ./*) pattern=$1;;
  esac
  shift
done
files=$(go list -tags="$tags" -f '{{range .GoFiles}}{{.}} {{end}}{{range .TestGoFiles}}{{.}} {{end}}' "$pattern") || exit 2
exec 3> "$report"
printf '{"Issues":[' >&3
separator=
for name in $files; do
  line=0
  while IFS= read -r text; do
    line=$((line + 1))
    case "$text" in
      *'// finding')
        printf '%s{"FromLinter":"fixture","Text":"finding","Pos":{"Filename":"%s/%s","Line":%s,"Column":1}}' "$separator" "${pattern#./}" "$name" "$line" >&3
        separator=,
        ;;
    esac
  done < "$pattern/$name"
done
printf ']}' >&3
exit 1
`
	bin := os.Getenv("QUALITY_TEST_GOLANGCI_BINARY")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "lint")
		if err := os.WriteFile(bin, []byte(lint), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := []string{"pkg/plain.go", "pkg/default.go", "pkg/tagged_test.go", "pkg/other_test.go"}
	env := run.Env{Temp: t.TempDir()}
	var merged []golangciFinding
	for _, pass := range []struct {
		tags, unread []string
		tagged       string
	}{
		{nil, []string{"pkg/other_test.go", "pkg/tagged_test.go"}, "pkg/default.go"},
		{[]string{"twobuild"}, []string{"pkg/default.go", "pkg/other_test.go"}, "pkg/tagged_test.go"},
	} {
		calls, unread, err := golangciInventory(t.Context(), root, files, []golangciCall{{Module: ".", Patterns: []string{"./pkg"}, GoWork: "off", Tags: pass.tags}})
		if err != nil || len(calls) != 1 {
			t.Fatalf("tags %v: calls %+v, %v", pass.tags, calls, err)
		}
		if !slices.Equal(unread, pass.unread) || !slices.Contains(calls[0].Covered, pass.tagged) {
			t.Fatalf("tags %v: unread %v, covered %v", pass.tags, unread, calls[0].Covered)
		}
		found, err := golangciRunCall(t.Context(), env, bin, filepath.Join(root, "config.yml"), root, calls[0])
		if err != nil || len(found) != 3 || !slices.ContainsFunc(found, func(f golangciFinding) bool { return f.Path == pass.tagged }) {
			t.Fatalf("tags %v: findings %+v (%v), want three including one in %s", pass.tags, found, err, pass.tagged)
		}
		merged = golangciMerge(merged, found)
	}
	if len(merged) != 4 {
		t.Fatalf("merged %+v, want four distinct findings", merged)
	}
}
