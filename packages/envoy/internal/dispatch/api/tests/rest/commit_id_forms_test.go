//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
)

// The prepared-pull check takes commit ids of either form, 40 lowercase hex digits in a SHA-1
// repository and 64 in a SHA-256 one. No test here opens a database: each drives a function the
// route calls before or beside its transaction.

func TestCommitIDFormsPreparedPullCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sha string
		want      bool
	}{
		{name: "sha1", sha: strings.Repeat("a", 40), want: true},
		{name: "sha256", sha: strings.Repeat("a", 64), want: true},
		{name: "uppercase 40", sha: strings.Repeat("A", 40)},
		{name: "uppercase 64", sha: strings.Repeat("A", 64)},
		{name: "39 digits", sha: strings.Repeat("a", 39)},
		{name: "63 digits", sha: strings.Repeat("a", 63)},
		{name: "65 digits", sha: strings.Repeat("a", 65)},
		{name: "zero 40", sha: strings.Repeat("0", 40)},
		{name: "zero 64", sha: strings.Repeat("0", 64)},
	} {
		if got := legion.PreparedPullCommitForTest(tc.sha); got != tc.want {
			t.Errorf("%s: preparedPullCommit(%d digits %q) = %t, want %t", tc.name, len(tc.sha), tc.sha, got, tc.want)
		}
	}
}

func TestCommitIDFormsPreparedPullCheckInputValidate(t *testing.T) {
	t.Parallel()
	const headRefusal = "head must be a nonzero whole commit SHA"
	const inputRefusal = "each saved input must have a name and a nonzero whole commit SHA"
	for _, tc := range []struct {
		name, head, input, refusal string
	}{
		{name: "sha1", head: strings.Repeat("a", 40), input: strings.Repeat("b", 40)},
		{name: "sha256", head: strings.Repeat("a", 64), input: strings.Repeat("b", 64)},
		{name: "uppercase head 64", head: strings.Repeat("A", 64), input: strings.Repeat("b", 64), refusal: headRefusal},
		{name: "head 63", head: strings.Repeat("a", 63), input: strings.Repeat("b", 64), refusal: headRefusal},
		{name: "head 65", head: strings.Repeat("a", 65), input: strings.Repeat("b", 64), refusal: headRefusal},
		{name: "head 39", head: strings.Repeat("a", 39), input: strings.Repeat("b", 40), refusal: headRefusal},
		{name: "zero head 64", head: strings.Repeat("0", 64), input: strings.Repeat("b", 64), refusal: headRefusal},
		{name: "zero head 40", head: strings.Repeat("0", 40), input: strings.Repeat("b", 40), refusal: headRefusal},
		{name: "uppercase input 64", head: strings.Repeat("a", 64), input: strings.Repeat("B", 64), refusal: inputRefusal},
		{name: "input 63", head: strings.Repeat("a", 64), input: strings.Repeat("b", 63), refusal: inputRefusal},
		{name: "input 65", head: strings.Repeat("a", 64), input: strings.Repeat("b", 65), refusal: inputRefusal},
		{name: "zero input 64", head: strings.Repeat("a", 64), input: strings.Repeat("0", 64), refusal: inputRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head, attempt := tc.head, 1
			input := legion.PreparedPullCheckInputForTest{Repository: "acme/widgets", Branch: "legion/ACME-1.d", Head: &head, Task: "d",
				Generation: 1, Attempt: &attempt, Inputs: map[string]string{"r": tc.input}}
			members := map[string]json.RawMessage{"head": json.RawMessage(`"` + tc.head + `"`)}
			err := legion.PreparedPullCheckInputValidateForTest(input, members)
			if tc.refusal == "" {
				if err != nil {
					t.Fatalf("validate(head %d, input %d digits) = %v, want it taken", len(tc.head), len(tc.input), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("validate(head %d digits %q, input %d digits %q) = %v, want %q", len(tc.head), tc.head, len(tc.input), tc.input, err, tc.refusal)
			}
		})
	}
}

// TestCommitIDFormsReadPreparedOpenPull serves GitHub's open-pull list from a local stand-in and
// checks that the head it lists is taken whole, or the list refused as inconsistent evidence.
func TestCommitIDFormsReadPreparedOpenPull(t *testing.T) {
	t.Parallel()
	const branch = "legion/ACME-1.d"
	for _, tc := range []struct {
		name, head, reason string
	}{
		{name: "sha1", head: strings.Repeat("a", 40)},
		{name: "sha256", head: strings.Repeat("a", 64)},
		{name: "uppercase 64", head: strings.Repeat("A", 64), reason: "pull_unavailable"},
		{name: "uppercase 40", head: strings.Repeat("A", 40), reason: "pull_unavailable"},
		{name: "39 digits", head: strings.Repeat("a", 39), reason: "pull_unavailable"},
		{name: "63 digits", head: strings.Repeat("a", 63), reason: "pull_unavailable"},
		{name: "65 digits", head: strings.Repeat("a", 65), reason: "pull_unavailable"},
		{name: "zero 64", head: strings.Repeat("0", 64), reason: "pull_unavailable"},
		{name: "zero 40", head: strings.Repeat("0", 40), reason: "pull_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			updated := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls" ||
					r.URL.Query().Get("head") != "acme:"+branch || r.URL.Query().Get("state") != "open" {
					http.Error(w, "unexpected request "+r.URL.String(), http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `[{"number":47,"state":"open","updated_at":%q,
					"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},
					"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/widgets"}}}]`,
					updated.Format(time.RFC3339), branch, tc.head, strings.Repeat("b", len(tc.head)))
			}))
			t.Cleanup(github.Close)
			client, err := githubapp.NewRepositoryReader(github.URL, func(context.Context, string, string) (string, int64, time.Time, error) {
				return "ghs_forms", 1, time.Now().Add(time.Hour), nil
			}, githubapp.WithHTTPClient(github.Client()))
			if err != nil {
				t.Fatal(err)
			}
			got, reason := legion.ReadPreparedOpenPullForTest(t.Context(), client, "acme", "widgets", "ghs_forms", branch)
			if reason != tc.reason {
				t.Fatalf("readPreparedOpenPull(head %d digits %q) = %+v, reason %q; want reason %q", len(tc.head), tc.head, got, reason, tc.reason)
			}
			if tc.reason != "" {
				return
			}
			want := legion.PreparedPullForTest{Repository: "acme/widgets", Number: 47, Branch: branch, Head: tc.head, BaseRef: "main"}
			if legion.PreparedPullObservationPreparedPullForTest(&got) != want || !legion.PreparedPullObservationUpdatedAtForTest(&got).Equal(updated) {
				t.Fatalf("readPreparedOpenPull(head %d digits) = %+v, want %+v at %s", len(tc.head), got, want, updated)
			}
		})
	}
}

func TestCommitIDFormsPreparedPullConflictsWithRecorded(t *testing.T) {
	t.Parallel()
	const branch = "legion/ACME-1.d"
	a40, a64 := strings.Repeat("a", 40), strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, recorded, observed string
		conflicts                bool
	}{
		{name: "sha1", recorded: a40, observed: a40},
		{name: "sha256", recorded: a64, observed: a64},
		{name: "recorded 64 against its 40-digit prefix", recorded: a64, observed: a40, conflicts: true},
		{name: "recorded 40-digit prefix against 64", recorded: a40, observed: a64, conflicts: true},
		{name: "recorded uppercase 64", recorded: strings.Repeat("A", 64), observed: a64, conflicts: true},
		{name: "recorded 65 against 64", recorded: strings.Repeat("a", 65), observed: a64, conflicts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			basis := *legion.NewPreparedPullBasisForTest(legion.PreparedPullBasisFieldsForTest{Heads: []delivery.AttributedHead{{Repo: "Acme/Widgets", Number: 47, HeadSHA: tc.recorded,
				HeadRef: branch, BaseRef: "main", InRepo: true, Open: true}}})
			observed := *legion.NewPreparedPullObservationForTest(legion.PreparedPullObservationFieldsForTest{PreparedPull: legion.PreparedPullForTest{Repository: "acme/widgets", Number: 47, Branch: branch,
				Head: tc.observed, BaseRef: "main"}})
			if got := legion.PreparedPullBasisConflictsWithRecordedForTest(basis, observed); got != tc.conflicts {
				t.Fatalf("conflictsWithRecorded(recorded %d digits, observed %d digits) = %t, want %t", len(tc.recorded), len(tc.observed), got, tc.conflicts)
			}
		})
	}
}
