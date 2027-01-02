package compare_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestComparedFiles(t *testing.T) {
	root := os.Getenv("COMPARED_FILES")
	if root == "" {
		t.Skip("COMPARED_FILES names no directory")
	}
	projects := map[string]bool{}
	for _, key := range strings.Fields(os.Getenv("COMPARED_PROJECTS")) {
		projects[key] = true
	}
	documents := compare.Documents{Pmdoc: doctext.Go(), Editor: editorcode.New(doctexttest.StartPeer(t), pmdoc.ServedSchema), Listed: compare.Spellings, Projects: projects}
	files, written, different, loneReturns := 0, 0, 0, 0
	forms, faults := map[string]*examples{}, map[string]*examples{}
	named := map[string][]string{}
	add := func(to map[string]*examples, name, file, detail string) {
		if strings.Contains(file, "testdata/") {
			name = "FIXTURE " + name
		} else {
			name = "REAL " + name
		}
		if to := strings.Contains(name, " place: ") || strings.Contains(name, " code: ") || strings.HasPrefix(name, "REAL ") && !strings.Contains(name, "both ends of table_header"); to && len(named[name]) < 40 && !slices.Contains(named[name], file) {
			named[name] = append(named[name], file)
		}
		if to[name] == nil {
			to[name] = &examples{}
		}
		to[name].add(file, "", detail)
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			if err == nil && (entry.Name() == "node_modules" || entry.Name() == ".git") {
				return filepath.SkipDir
			}
			return err
		}
		if !strings.HasSuffix(path, ".md") && !strings.HasSuffix(path, ".mdx") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file, _ := filepath.Rel(root, path)
		markdown := string(content)
		files++
		if strings.Contains(strings.ReplaceAll(markdown, "\r\n", "\n"), "\r") {
			loneReturns++
			add(forms, "holds a lone carriage return", file, "")
		}
		found, err := documents.Compare(t.Context(), markdown)
		if err != nil {
			found.Faults = append(found.Faults, compare.Fault{Kind: "no answer", Detail: err.Error()})
		}
		if found.Written {
			written++
		}
		if len(found.Faults) > 0 {
			different++
		}
		for _, name := range found.Spellings {
			add(forms, "spelling: "+name, file, "")
		}
		for _, name := range found.CodeForms {
			add(forms, "code: "+name, file, "")
		}
		for _, name := range found.PlaceForms {
			add(forms, "place: "+name, file, "")
		}
		for source, kind := range found.Refused {
			add(forms, fmt.Sprintf("refused by both (source %d): %s", source, kind), file, "")
		}
		for _, fault := range found.Faults {
			add(faults, causeOf(fault), file, fault.Detail)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d files, both copies wrote %d, %d differ, %d hold a lone carriage return", files, written, different, loneReturns)
	for name, files := range named {
		t.Logf("NAMED %s: %d files: %s", name, len(files), strings.Join(files, " "))
	}
	for _, name := range sortedKeys(forms) {
		t.Logf("%d × %s\n  - %s", forms[name].count, name, strings.Join(forms[name].texts, "\n  - "))
	}
	for _, name := range sortedKeys(faults) {
		t.Errorf("%d × %s\n  - %s", faults[name].count, name, strings.Join(faults[name].texts, "\n  - "))
	}
}
