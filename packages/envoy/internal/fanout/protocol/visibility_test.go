//go:build natslive

package protocol

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheSharedPassVisibilityFailsClosedWithoutAFreshRevision(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	revision := uint64(7)
	for _, row := range []struct {
		name string
		line listenerwire.FanoutAuthorityState
		want native.ProjectVisibility
	}{
		{"a fresh public line", listenerwire.FanoutAuthorityState{PassVisibility: listenerwire.FanoutProjectVisibilityPublic, PassVisibilityRevision: &revision, PassVisibilityAt: at}, native.ProjectVisibilityPublic},
		{"a private line", listenerwire.FanoutAuthorityState{PassVisibility: listenerwire.FanoutProjectVisibilityPrivate, PassVisibilityRevision: &revision, PassVisibilityAt: at}, native.ProjectVisibilityPrivate},
		{"a failed line", listenerwire.FanoutAuthorityState{}, native.ProjectVisibilityUnknown},
		{"public without a revision", listenerwire.FanoutAuthorityState{PassVisibility: listenerwire.FanoutProjectVisibilityPublic, PassVisibilityAt: at}, native.ProjectVisibilityUnknown},
		{"a stale public line", listenerwire.FanoutAuthorityState{PassVisibility: listenerwire.FanoutProjectVisibilityPublic, PassVisibilityRevision: &revision, PassVisibilityAt: at.Add(-time.Minute - time.Nanosecond)}, native.ProjectVisibilityUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := &Partition{cfg: Config{FreshnessWindow: time.Minute}, state: State{Authority: map[string]listenerwire.FanoutAuthorityState{"INFRA": row.line}}}
			if got := p.VisibilityAt("INFRA", at); got != row.want {
				t.Fatalf("visibility is %q, want %q", got, row.want)
			}
			if got := p.VisibilityAt("missing", at); got != native.ProjectVisibilityUnknown {
				t.Fatalf("missing project's visibility is %q, want unknown", got)
			}
		})
	}
}
