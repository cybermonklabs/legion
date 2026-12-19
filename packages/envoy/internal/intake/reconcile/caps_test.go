//go:build unix

package reconcile_test

//ci:reads packages/envoy/internal/intake/github/testdata/head-merged-* TestDottedRepositoryNamesKeepIndependentReconcileProgress serves the captured checks of a merged head under each repository's original identity

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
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

func TestDottedRepositoryNamesKeepIndependentReconcileProgress(t *testing.T) {
	t.Parallel()
	owner := strings.Repeat("O", 39)
	w := newWorldWithInstallations(t, map[string]string{owner: "11"})
	names := []string{".github", "_github", "a..b", "a__b", "repo.", "repo_", "PlainRepo", "." + strings.Repeat("r", 98) + "."}
	w.covered = make([]string, 0, len(names))
	for _, name := range names {
		w.covered = append(w.covered, owner+"/"+name)
		w.serve(head{CIHead: contracts.CIHead{Owner: owner, Repo: name, Number: "5874", SHA: "1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b"},
			runs: "head-merged-check-runs.txt", suites: "head-merged-check-suites.txt", statuses: "head-merged-statuses.txt"}, false)
	}
	w.reconcile.Pass(w.ctx)

	runs := runNames(t, "head-merged-check-runs.txt")
	revisions := make(map[uint64]string)
	for _, name := range names {
		key := reconcile.ProgressKey(owner, name)
		want := "reconcile." + strings.ToLower(owner) + "." + strings.ReplaceAll(strings.ToLower(name), ".", "=")
		if key != want || len(key) != len("reconcile."+owner+"."+name) {
			t.Errorf("ProgressKey(%q, %q) = %q, want same-length %q", owner, name, key, want)
		}
		if got := reconcile.ProgressKey(strings.ToLower(owner), strings.ToLower(name)); got != key {
			t.Errorf("progress key changes with owner or repository case: %q != %q", got, key)
		}
		entry, err := w.state.Get(key)
		if err != nil {
			t.Errorf("read persisted progress of %q: %v\n%s", name, err, w.logs.String())
			continue
		}
		if previous, exists := revisions[entry.Revision()]; exists {
			t.Errorf("%q and %q share progress revision %d", previous, name, entry.Revision())
		}
		revisions[entry.Revision()] = name
		var stored map[string]any
		if err := json.Unmarshal(entry.Value(), &stored); err != nil {
			t.Fatal(err)
		}
		if stored["started_at"] == nil || stored["finished_at"] == nil {
			t.Errorf("%q has no finished progress: %s", name, entry.Value())
		}
		h := contracts.CIHead{Owner: owner, Repo: name, Number: "5874", SHA: "1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b"}
		w.requireRuns(h, runs)
		if !w.reconcile.Covers(owner, name) {
			t.Errorf("the finished reconcile does not cover %s/%s", owner, name)
		}
		for _, path := range []string{
			"/repos/" + owner + "/" + name + "/pulls",
			"/repos/" + owner + "/" + name + "/commits/" + h.SHA + "/check-runs",
			"/repos/" + owner + "/" + name + "/commits/" + h.SHA + "/check-suites",
			"/repos/" + owner + "/" + name + "/commits/" + h.SHA + "/statuses",
		} {
			if w.github.Count(path) == 0 {
				t.Errorf("GitHub received no request under the original repository identity: %s", path)
			}
		}
	}
}
