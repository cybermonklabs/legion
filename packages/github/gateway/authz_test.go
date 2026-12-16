package gateway_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway"
	"github.com/sjawhar/legion/github/internal/testissuer"
)

// TestOnlyADelegatorMayDelegate: a delegation states the grant a call is made for, so the gateway
// takes one only from a workload GITHUB_GATEWAY_DELEGATORS lists by its issuer, namespace and
// ServiceAccount; any other caller's delegation is refused before GitHub is asked anything.
func TestOnlyADelegatorMayDelegate(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, nil, []byte(`[]`))
	second := testissuer.Start(t)
	gw := r.replica(func(cfg *gateway.Config) {
		verifier, err := callerid.NewVerifier(t.Context(), callerid.Config{Issuer: second.URL(), Audience: audience, Client: second.Client()})
		if err != nil {
			t.Fatalf("start the second issuer's verifier: %v", err)
		}
		cfg.Verifiers = append(cfg.Verifiers, verifier)
	})
	d := grant("grant-a")
	const path = "/repos/acme/widgets/pulls"

	for _, row := range []struct {
		name   string
		bearer string
	}{
		{"a worker's own ServiceAccount", r.issuer.Token(t, "legion", "legion-worker", audience)},
		{"the delegator's namespace and ServiceAccount from an issuer not listed with them", second.Token(t, "dispatch", "envoy-broker", audience)},
	} {
		got := r.send(gw, call{method: http.MethodGet, path: path, bearer: row.bearer, d: &d})
		requireRefusal(t, "a delegation from "+row.name, got, http.StatusForbidden, gatewaywire.RefusalDelegationRefused)
	}
	if calls := r.callsTo(path); len(calls) != 0 {
		t.Fatalf("GitHub saw %+v for a refused delegation, want no request", calls)
	}
	requireSource(t, "the listed delegator's read", r.send(gw, call{method: http.MethodGet, path: path, bearer: r.delegator(), d: &d}),
		http.StatusOK, gatewaywire.SourceGitHub)
}

// TestAReadOfAnotherOwnersRepositoryStaysOnTheGrantsInstallation: a delegated read is sent on a
// token of the installation of the account the airlock chose, never of the installation of the
// repository's owner, so a grant of one account cannot read another account's private repositories
// through that account's installation.
func TestAReadOfAnotherOwnersRepositoryStaysOnTheGrantsInstallation(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.SetRepository("other", "tools", 2001, false)
	r.github.SetBody(http.MethodGet, "/repos/other/tools/pulls", http.StatusOK, nil, []byte(`[{"number":1}]`))
	const path = "/repos/other/tools/pulls"

	for i, row := range []struct {
		name   string
		d      gatewaywire.Delegation
		scoped bool
	}{
		{"a grant of every repository of acme", grant("grant-every"), false},
		{"a grant of one repository of acme", grant("grant-one", "acme/widgets"), true},
	} {
		requireSource(t, row.name+"'s read of other/tools", r.read(row.d, path), http.StatusOK, gatewaywire.SourceGitHub)
		calls := r.callsTo(path)
		if len(calls) != i+1 {
			t.Fatalf("GitHub saw %d requests for other/tools after %s's read, want %d", len(calls), row.name, i+1)
		}
		installation, scoped := r.installationOf(calls[i].AuthDigest)
		if installation != acmeID || scoped != row.scoped {
			t.Fatalf("%s's read of other/tools was sent on a token of installation %d (narrowed %t), want acme's %d (narrowed %t)",
				row.name, installation, scoped, acmeID, row.scoped)
		}
	}
}

// TestAnImmutableAnswerIsServedOnlyInScope: a kept compare is served with no request to a grant
// whose scope holds its repository and whose permissions meet the ones GitHub accepted it under;
// a grant without them goes to GitHub, and GitHub's answer is checked against its permissions.
func TestAnImmutableAnswerIsServedOnlyInScope(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	base, head := strings.Repeat("c", 40), strings.Repeat("d", 40)
	compare := []byte(`{"status":"ahead","ahead_by":1}`)
	r.github.SetCommitCompare(base, head, compare)
	path := "/repos/acme/widgets/compare/" + base + "..." + head

	requireSource(t, "the first read", r.read(grant("grant-a", "acme/widgets"), path), http.StatusOK, gatewaywire.SourceGitHub)
	inScope := r.read(grant("grant-b", "acme/widgets"), path)
	requireSource(t, "a read by another grant of acme/widgets", inScope, http.StatusOK, gatewaywire.SourceImmutable)
	if !bytes.Equal(inScope.body, compare) {
		t.Fatalf("the kept compare answered %s, want %s", inScope.body, compare)
	}
	withoutContents := grant("grant-c", "acme/widgets")
	delete(withoutContents.Permissions, "contents")
	requireRefusal(t, "a read by a grant of acme/widgets without contents", r.read(withoutContents, path),
		http.StatusForbidden, gatewaywire.RefusalPermissionNotHeld)
	if calls := r.callsTo(path); len(calls) != 2 {
		t.Fatalf("GitHub saw %d requests for the compare, want 2: the grant without contents went to GitHub", len(calls))
	}
}

// TestAnImmutableAnswerOfAnotherAccountGoesToGitHub: a kept answer of acme's repository is never
// served to a grant of another account, even of a public repository that account's installation
// may read: that read goes to GitHub on the other account's own installation token.
func TestAnImmutableAnswerOfAnotherAccountGoesToGitHub(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.SetRepository("acme", "site", 1002, false)
	base, head := strings.Repeat("e", 40), strings.Repeat("f", 40)
	r.github.SetCommitCompare(base, head, []byte(`{"status":"ahead","ahead_by":2}`))
	path := "/repos/acme/site/compare/" + base + "..." + head

	requireSource(t, "acme's first read", r.read(grant("grant-a"), path), http.StatusOK, gatewaywire.SourceGitHub)
	requireSource(t, "acme's second read", r.read(grant("grant-b"), path), http.StatusOK, gatewaywire.SourceImmutable)
	other := grant("grant-other")
	other.Account = "other"
	other.Permissions = map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}
	requireSource(t, "a read by a grant of other", r.read(other, path), http.StatusOK, gatewaywire.SourceGitHub)
	calls := r.callsTo(path)
	if len(calls) != 2 {
		t.Fatalf("GitHub saw %d requests for the compare, want 2", len(calls))
	}
	if installation, _ := r.installationOf(calls[1].AuthDigest); installation != otherID {
		t.Fatalf("other's read was sent on a token of installation %d, want other's %d", installation, otherID)
	}
}
