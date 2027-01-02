//go:build testhooks

package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

//nolint:paralleltest // it installs the process-wide manifest at each version.
func TestOlderManifestsReadTypedBlockYjsFixtures(t *testing.T) {
	fixtures := loadFixtures(t)
	trees := make([]*Node, len(fixtures))
	for i, fx := range fixtures {
		tree, err := FromJSON(fx.PMJSON)
		if err != nil {
			t.Fatalf("fixture %s: %v", fx.Name, err)
		}
		trees[i] = tree
	}
	for _, tc := range []struct {
		block, attribute string
		version          int
	}{
		{"plan_task", "merges", 10},
		{"plan_task", "parent", 6},
		{"ask", "shaped", 11},
		{"check", "ci_repo", 13},
		{"plan_task", "size", 15},
		{"plan_task", "issue", 16},
		{"plan_task", "pull_request", 19},
		{"requirement", "kind", 22},
		{"check", "statement", 22},
	} {
		t.Run(tc.block+"."+tc.attribute, func(t *testing.T) {
			attribute := Element{Kind: AttributeElement, Block: tc.block, Name: tc.attribute}
			if versions, declared := attribute.Versions(); !declared || versions.Since != tc.version+1 {
				t.Fatalf("%s = %+v, %t; want it read from version %d", attribute, versions, declared, tc.version+1)
			}
			var holding []fixture
			for i, fx := range fixtures {
				if DocumentSince(trees[i]) > tc.version {
					continue
				}
				Walk(trees[i], func(n *Node) bool {
					if n.Type != tc.block {
						return true
					}
					holding = append(holding, fx)
					return false
				})
			}
			if len(holding) == 0 {
				t.Fatalf("no fixture holds a %s block", tc.block)
			}
			restore, err := UseManifestForTest(manifestAsOf(t, tc.version))
			if err != nil {
				t.Fatalf("install manifest at version %d: %v", tc.version, err)
			}
			t.Cleanup(restore)
			for _, fx := range holding {
				if _, err := readFixtureUpdate(t, fx); err != nil {
					t.Errorf("version %d reading fixture %s: %v", tc.version, fx.Name, err)
				}
			}
		})
	}
	t.Run("staged pull_request", func(t *testing.T) {
		attribute := Element{Kind: AttributeElement, Block: "plan_task", Name: "pull_request"}
		versions, declared := attribute.Versions()
		if !declared {
			t.Fatalf("the manifest declares no %s", attribute)
		}
		version := versions.Since - 1
		restore, err := UseManifestForTest(manifestAsOf(t, version))
		if err != nil {
			t.Fatalf("install manifest at version %d: %v", version, err)
		}
		t.Cleanup(restore)
		for _, fx := range loadFixtureFile(t, "plan-with-pull-request.json") {
			if _, err := readFixtureUpdate(t, fx); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "pull_request") {
				t.Errorf("version %d reading staged fixture %s: %v, want ErrUnknownElement naming pull_request", version, fx.Name, err)
			}
		}
	})
}
