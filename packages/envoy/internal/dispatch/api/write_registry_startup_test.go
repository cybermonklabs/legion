//go:build !race

package api

import (
	"slices"
	"strings"
	"testing"
)

func TestRegistryStartupFieldKeepsItsConcreteSender(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	for _, row := range []struct {
		name string
		raw  bool
	}{
		{"rawStartupWorker.Handle", true},
		{"recordedStartupWorker.Handle", false},
	} {
		root := s.named["writeguards."+row.name]
		if root == nil {
			t.Fatal("missing fixture " + row.name)
		}
		for guard, findings := range s.fixtureGuardFindings(root) {
			found := slices.ContainsFunc(findings, func(d guardDiagnostic) bool { return d.fn == root && strings.Contains(d.why, "startup-raw") })
			if row.raw && !found {
				t.Errorf("%s lost startup-stored raw sender", guard)
			}
			if !row.raw && len(findings) > 0 {
				t.Errorf("%s contaminated recorded startup sender: %v", guard, findings)
			}
		}
	}
}
