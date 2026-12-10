package envoyload

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoCapturedFileNamesABucketOrAHost verifies every committed captured fixture under
// testdata/captured/ is free of private bucket URLs (gs://), private internal or tailnet host
// names (.internal, ts.net), and non-public Kubernetes label or annotation domains, and that every
// non-documentation fixture is accounted for in scrub-manifest.json.
func TestNoCapturedFileNamesABucketOrAHost(t *testing.T) {
	t.Parallel()

	root := filepath.Join("testdata", "captured")
	manifestBytes, err := os.ReadFile(filepath.Join(root, "scrub-manifest.json"))
	if err != nil {
		t.Fatalf("read scrub-manifest.json: %v", err)
	}
	var manifest struct {
		Schema int `json:"schema"`
		Files  []struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
		} `json:"files"`
	}
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("parse scrub-manifest.json: %v", err)
	}
	if manifest.Schema != 1 || len(manifest.Files) == 0 {
		t.Fatalf("scrub-manifest.json has schema=%d files=%d, want schema 1 with entries", manifest.Schema, len(manifest.Files))
	}
	listed := make(map[string]bool, len(manifest.Files))
	for _, f := range manifest.Files {
		listed[f.Path] = true
	}

	forbidden := []struct {
		name string
		re   *regexp.Regexp
	}{
		{"a gs:// bucket URL", regexp.MustCompile(`(?i)gs://`)},
		{"a .internal host", regexp.MustCompile(`(?i)[a-z0-9-]+\.internal\b`)},
		{"a ts.net host", regexp.MustCompile(`(?i)[a-z0-9-]+\.ts\.net\b`)},
	}

	seen := make(map[string]bool)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel != "README.md" && rel != "scrub-manifest.json" {
			seen[rel] = true
			if !listed[rel] {
				t.Errorf("%s is under testdata/captured/ but missing from scrub-manifest.json", rel)
			}
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(rel, ".gz") {
			gr, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return err
			}
			data, err = io.ReadAll(gr)
			_ = gr.Close()
			if err != nil {
				return err
			}
		}
		lower := bytes.ToLower(data)
		for _, rule := range forbidden {
			if loc := rule.re.FindIndex(lower); loc != nil {
				line := 1 + bytes.Count(lower[:loc[0]], []byte("\n"))
				t.Errorf("%s:%d names %s", rel, line, rule.name)
			}
		}
		for _, re := range labelKeyRules {
			for _, m := range re.FindAllSubmatchIndex(lower, -1) {
				domain := string(lower[m[2]:m[3]])
				if !publicLabelDomain(domain) {
					line := 1 + bytes.Count(lower[:m[2]], []byte("\n"))
					t.Errorf("%s:%d names a label or annotation key under non-public domain %q", rel, line, domain)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for path := range listed {
		if !seen[path] {
			t.Errorf("scrub-manifest.json lists %s which does not exist under %s", path, root)
		}
	}
}
