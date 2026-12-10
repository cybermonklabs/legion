//go:build unix

package reconcile_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/intake/reconcile"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Repositories at GitHub's owner and name limits get progress. A repository one byte past either
// limit writes no key at all, including call counts, and is logged with its owner and name.
func TestARepositoryPastGitHubsLimitsWritesNoKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		owner, repo int
		written     bool
	}{
		{"exact limits", 39, 100, true},
		{"owner one byte over", 40, 100, false},
		{"name one byte over", 39, 101, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, name := strings.Repeat("o", row.owner), strings.Repeat("r", row.repo)
			w := newWorldWithInstallations(t, map[string]string{owner: "11"})
			w.covered = []string{owner + "/" + name}
			w.reconcile.Pass(w.ctx)

			_, progressErr := w.state.Get(reconcile.ProgressKey(owner, name))
			if row.written {
				if progressErr != nil {
					t.Fatalf("repository at the limits has no progress: %v\n%s", progressErr, w.logs.String())
				}
			} else {
				if !errors.Is(progressErr, nats.ErrKeyNotFound) {
					t.Errorf("oversized repository progress read = %v, want no key", progressErr)
				}
				keys, err := w.state.Legacy().Keys()
				if !errors.Is(err, nats.ErrNoKeysFound) || len(keys) != 0 {
					t.Errorf("oversized repository wrote envoy_intake_state keys %v (read error %v)", keys, err)
				}
			}
			_, logged := logtest.LineWhere(logtest.JSONLines(t, w.logs.String()), func(line map[string]any) bool {
				return line["level"] == "ERROR" && line["owner"] == owner && line["name"] == name
			})
			if logged == row.written {
				t.Errorf("ERROR line naming owner and name present = %t, want %t\n%s", logged, !row.written, w.logs.String())
			}
		})
	}
}
