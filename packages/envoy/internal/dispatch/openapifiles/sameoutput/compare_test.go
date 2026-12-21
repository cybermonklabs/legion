package sameoutput

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles/comparisondata"
)

// TestOldOpenAPIFilesMatchWholeDocumentWriter is the Go side of R44 row N-7112-4: it compares the
// retained old openapifiles Write+Read path against the actual new whole-document writer
// (api.RenderOpenAPI, api.EncodeOpenAPI and api.WriteDocument) byte for byte, with no allowed
// differences, on both recorded route-table documents, the fixed boundary cases and 1,000
// documents generated from seed 6472. It also holds testdata/generated-documents.json equal to the
// fixed and seeded documents and their old Split files so the TypeScript comparison test reads the
// exact same inputs.
func TestOldOpenAPIFilesMatchWholeDocumentWriter(t *testing.T) {
	recorded, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatalf("api.RenderOpenAPI: %v", err)
	}
	if len(recorded) != 2 {
		t.Fatalf("api.RenderOpenAPI returned %d documents, want 2 (/api/v1 and /api/v2)", len(recorded))
	}
	directory := t.TempDir()

	metas := make([]comparisondata.RecordedMeta, 0, len(recorded))
	for _, doc := range recorded {
		name := fmt.Sprintf("recorded /api/v%d", doc.Version)
		newPath := filepath.Join(directory, "new", fmt.Sprintf("v%d.json", doc.Version))
		if err := api.WriteDocument(newPath, doc.Bytes); err != nil {
			t.Fatalf("%s: api.WriteDocument: %v", name, err)
		}
		want, err := os.ReadFile(newPath)
		if err != nil {
			t.Fatalf("%s: read whole document: %v", name, err)
		}
		oldPath := filepath.Join(directory, "old", fmt.Sprintf("v%d.json", doc.Version))
		if err := Write(oldPath, doc.Bytes); err != nil {
			t.Fatalf("%s: old Write: %v", name, err)
		}
		got, err := Read(oldPath)
		if err != nil {
			t.Fatalf("%s: old Read: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: old Write+Read differs from whole-document writer (%d vs %d bytes)", name, len(got), len(want))
		}
		meta, err := comparisondata.ExtractRecordedMeta(want)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		metas = append(metas, meta)
	}

	specs, err := comparisondata.GenerateSpecs(comparisondata.Seed, comparisondata.GeneratedCount, metas)
	if err != nil {
		t.Fatalf("GenerateSpecs: %v", err)
	}
	// The fixed boundary cases alone: GeneratedCount counts only the seeded documents after them.
	fixed, err := comparisondata.GenerateSpecs(comparisondata.Seed, 0, metas)
	if err != nil {
		t.Fatalf("GenerateSpecs with no seeded documents: %v", err)
	}
	if seeded := len(specs) - len(fixed); seeded != comparisondata.GeneratedCount {
		t.Fatalf("GenerateSpecs returned %d seeded documents after its %d fixed cases, want %d", seeded, len(fixed), comparisondata.GeneratedCount)
	}

	corpusDocs := make([]comparisondata.GeneratedDocument, 0, len(specs))
	var sawEmptyPaths, sawEmptyComponents, sawDefaultWithCode, sawOtherSection bool
	requiredChars := map[string]bool{
		"/": false, "{": false, "}": false, "%": false, "~": false, ".": false,
		" ": false, "<": false, ">": false, "&": false, "\u2028": false, "日本語": false,
	}

	for index, entry := range specs {
		rendered, err := api.EncodeOpenAPI(entry.Spec)
		if err != nil {
			t.Fatalf("%s: api.EncodeOpenAPI: %v", entry.Name, err)
		}
		newPath := filepath.Join(directory, "new", fmt.Sprintf("gen-%d.json", index))
		if err := api.WriteDocument(newPath, rendered); err != nil {
			t.Fatalf("%s: api.WriteDocument: %v", entry.Name, err)
		}
		want, err := os.ReadFile(newPath)
		if err != nil {
			t.Fatalf("%s: read whole document: %v", entry.Name, err)
		}
		oldPath := filepath.Join(directory, "old", fmt.Sprintf("gen-%d.json", index))
		if err := Write(oldPath, rendered); err != nil {
			t.Fatalf("%s: old Write: %v", entry.Name, err)
		}
		got, err := Read(oldPath)
		if err != nil {
			t.Fatalf("%s: old Read: %v", entry.Name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: old Write+Read differs from whole-document writer\nold:\n%s\nnew:\n%s", entry.Name, got, want)
		}
		splitFiles, err := Split(rendered)
		if err != nil {
			t.Fatalf("%s: old Split: %v", entry.Name, err)
		}
		filesMap := make(map[string]string, len(splitFiles))
		for k, v := range splitFiles {
			filesMap[filepath.ToSlash(k)] = string(v)
		}
		corpusDocs = append(corpusDocs, comparisondata.GeneratedDocument{
			Name:     entry.Name,
			Document: string(want),
			Files:    filesMap,
		})

		if entry.Spec.Paths != nil && len(entry.Spec.Paths.MapOfPathItemValues) == 0 {
			sawEmptyPaths = true
		}
		if entry.Spec.Components != nil && entry.Spec.MapOfAnything["components"] == nil {
			sawEmptyComponents = true
		}
		if entry.Spec.Paths != nil {
			for key, item := range entry.Spec.Paths.MapOfPathItemValues {
				for ch := range requiredChars {
					if strings.Contains(key, ch) {
						requiredChars[ch] = true
					}
				}
				if item.Get != nil && item.Get.Responses != nil && item.Get.Responses.Default != nil && len(item.Get.Responses.MapOfResponseOrReferenceValues) > 0 {
					sawDefaultWithCode = true
				}
			}
		}
		if rawComps, ok := entry.Spec.MapOfAnything["components"].(map[string]any); ok {
			for section, members := range rawComps {
				if section != "schemas" {
					sawOtherSection = true
				}
				if entries, ok := members.(map[string]any); ok {
					for name := range entries {
						for ch := range requiredChars {
							if strings.Contains(name, ch) {
								requiredChars[ch] = true
							}
						}
					}
				}
			}
		}
	}

	if !sawEmptyPaths || !sawEmptyComponents || !sawDefaultWithCode || !sawOtherSection {
		t.Fatalf("generated corpus missing required structure coverage: emptyPaths=%v emptyComponents=%v defaultWithCode=%v otherSection=%v",
			sawEmptyPaths, sawEmptyComponents, sawDefaultWithCode, sawOtherSection)
	}
	for ch, seen := range requiredChars {
		if !seen {
			t.Fatalf("generated corpus never exercised key substring %q", ch)
		}
	}

	corpus := comparisondata.GeneratedCorpus{
		Comment:   "Written by `UPDATE_FIXTURES=1 go test ./internal/dispatch/openapifiles/sameoutput` in packages/envoy: the fixed boundary cases and the 1,000 documents generated from seed 6472, with their old Split files, for R44 row N-7112-4. packages/contracts/scripts/sameoutput/openapi-files.test.ts reads this file.",
		Seed:      comparisondata.Seed,
		Documents: corpusDocs,
	}
	encoded, err := json.Marshal(corpus)
	if err != nil {
		t.Fatalf("marshal shared inputs file: %v", err)
	}
	encoded = append(encoded, '\n')

	corpusPath := filepath.Join("testdata", "generated-documents.json")
	if os.Getenv("UPDATE_FIXTURES") == "1" {
		if err := os.MkdirAll(filepath.Dir(corpusPath), 0o755); err != nil {
			t.Fatalf("mkdir testdata: %v", err)
		}
		if err := os.WriteFile(corpusPath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", corpusPath, err)
		}
	}
	committed, err := os.ReadFile(corpusPath)
	if err != nil {
		t.Fatalf("read %s (run `UPDATE_FIXTURES=1 go test ./internal/dispatch/openapifiles/sameoutput` in packages/envoy to write it): %v", corpusPath, err)
	}
	if !bytes.Equal(committed, encoded) {
		t.Fatalf("%s differs from seed %d output: run `UPDATE_FIXTURES=1 go test ./internal/dispatch/openapifiles/sameoutput` in packages/envoy", corpusPath, comparisondata.Seed)
	}
}
