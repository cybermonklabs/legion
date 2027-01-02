package prompts

// Negative control of c-one-file (INFRA-6331 Verification v112), run at main
// 398b70c60159342a5175dc81bf6a27d3dfde8aac, before the rebuild. The same reading as
// TestInfra6331OneFile at the head, written against that commit's composer API. It must fail on
// all three counts: the implementer, the tester and the reviewer each join two own files
// (core/<role>.md, then <role>.md); roles/mechanics/interactive.md is joined by no launch; and
// Compose folds the parts under generated section headings, so a composed prompt is not its part
// files joined whole. Each FAIL line below is one observed count.

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestInfra6331OneFileAt398b70c6(t *testing.T) {
	var files []string
	if err := filepath.WalkDir(partsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(path, partsDir+"/")
		if entry.IsDir() {
			if path != partsDir {
				t.Logf("FAIL: %s/%s/ is a directory; each part is one file under roles/", partsDir, rel)
			}
			return nil
		}
		files = append(files, rel)
		return nil
	}); err != nil {
		t.Fatalf("walk %s: %v", partsDir, err)
	}
	sort.Strings(files)
	t.Logf("roles/ holds %d files: %s", len(files), strings.Join(files, " "))
	if _, err := os.Stat(filepath.Join(partsDir, "core")); err == nil {
		t.Logf("FAIL: %s/core exists", partsDir)
	}

	dir := t.TempDir()
	c, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	partDir := filepath.Join(dir, "prompts", partsDir)
	joined := map[string]bool{}
	for _, info := range runtime.Backends {
		if info.PromptPart != "" {
			joined[info.PromptPart] = true
		}
	}
	for _, p := range []string{podPart, commonPart} { // a plan's own step: pod, the plan's file, common
		joined[p] = true
	}
	for _, p := range []string{controllerPart, commonPart, "controller-interactive.md", "controller-headless.md"} {
		joined[p] = true
	}
	for _, role := range subOwnerRoles {
		for _, p := range subOwnerParts(role) {
			joined[p] = true
		}
	}

	counts := map[string]bool{}
	for _, role := range ComposedRoles() {
		kinds := map[string]bool{"worker": false}
		if role == claim.RoleArchitect {
			kinds = map[string]bool{"root": true, "child": false}
		}
		var own []string
		first := true
		for kind, isRoot := range kinds {
			parts := slices.Concat(compositions[role](isRoot), issueParts)
			for _, p := range parts {
				joined[p] = true
			}
			var text []string
			for _, p := range parts {
				if !slices.Contains(issueParts, p) {
					text = append(text, p)
				}
			}
			if first {
				own, first = text, false
			} else {
				own = slices.DeleteFunc(slices.Clone(own), func(p string) bool { return !slices.Contains(text, p) })
			}
			got, err := c.Compose(role, isRoot)
			if err != nil {
				t.Fatalf("Compose(%s, %v): %v", role, isRoot, err)
			}
			body, err := os.ReadFile(got.RolePromptPaths[0])
			if err != nil {
				t.Fatalf("read the composed prompt of %s %s: %v", role, kind, err)
			}
			var pieces [][]byte
			for _, p := range parts {
				piece, err := os.ReadFile(filepath.Join(partDir, p))
				if err != nil {
					t.Fatalf("read the part %s: %v", p, err)
				}
				pieces = append(pieces, piece)
			}
			if want := bytes.Join(pieces, []byte("\n")); !bytes.Equal(body, want) {
				t.Logf("FAIL: %s %s: the composed prompt is not its part files joined whole (%d bytes composed, %d joined)",
					role, kind, len(body), len(want))
				counts["folded"] = true
			}
		}
		if len(own) != 1 {
			t.Logf("FAIL: the %s's own text comes from %d files: %v", role, len(own), own)
			counts["two own files"] = true
		} else {
			t.Logf("own text of the %s: %v", role, own)
		}
	}
	for _, file := range files {
		if !joined[file] {
			t.Logf("FAIL: roles/%s is joined by no composition and appended by no launch", file)
			counts["unjoined file"] = true
		}
	}
	t.Logf("counts that fail at 398b70c6: %v", slices.Sorted(maps.Keys(counts)))
	// The control holds when the reading fails on all three counts.
	if len(counts) != 3 {
		t.Errorf("the reading failed on %d of the three counts at 398b70c6: %v", len(counts), counts)
	}
}
