package gateway_test

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// TestARepeatFromAnotherGrantIsRevalidated: GitHub answers a JSON validator with 304 only for the
// exact Authorization that got it, so a read by a second grant, which the broker would have sent on
// a token of its own, is revalidated on the one installation token the first read used, and GitHub
// charges the pair once.
func TestARepeatFromAnotherGrantIsRevalidated(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	pulls := []byte(`[{"number":7,"title":"one"}]`)
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, nil, pulls)

	first := r.read(grant("grant-a"), "/repos/acme/widgets/pulls?state=open")
	requireSource(t, "the first grant's read", first, http.StatusOK, gatewaywire.SourceGitHub)
	second := r.read(grant("grant-b"), "/repos/acme/widgets/pulls?state=open")
	requireSource(t, "another grant's repeat of it", second, http.StatusOK, gatewaywire.SourceRevalidated)
	if !bytes.Equal(first.body, pulls) || !bytes.Equal(second.body, pulls) {
		t.Fatalf("the two answers' bodies = %s and %s, want GitHub's %s for both", first.body, second.body, pulls)
	}
	calls := r.callsTo("/repos/acme/widgets/pulls")
	charged := 0
	for _, c := range calls {
		if c.Charged {
			charged++
		}
	}
	if len(calls) != 2 || charged != 1 || calls[1].Status != http.StatusNotModified {
		t.Fatalf("GitHub saw %+v, want two requests, the second answered 304 and only the first charged", calls)
	}
}

// TestAComparisonOfTwoSHAsIsAskedOnce: a compare of two full SHAs cannot change, so after the first
// read keeps it, other grants' reads of it make no request at all.
func TestAComparisonOfTwoSHAsIsAskedOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	compare := []byte(`{"status":"ahead","ahead_by":1,"commits":[{"sha":"` + head + `"}]}`)
	r.github.SetCommitCompare(base, head, compare)
	path := "/repos/acme/widgets/compare/" + base + "..." + head

	for i, want := range []gatewaywire.Source{gatewaywire.SourceGitHub, gatewaywire.SourceImmutable, gatewaywire.SourceImmutable} {
		got := r.read(grant("grant-"+string(rune('a'+i))), path)
		requireSource(t, "read "+string(rune('1'+i))+" of the compare", got, http.StatusOK, want)
		if !bytes.Equal(got.body, compare) {
			t.Fatalf("read %d of the compare answered %s, want GitHub's %s", i+1, got.body, compare)
		}
	}
	if calls := r.callsTo(path); len(calls) != 1 {
		t.Fatalf("GitHub saw %d requests for the compare, want 1: %+v", len(calls), calls)
	}
}

// TestAValidatorDiesWithItsTokenGeneration: a validator is kept under the generation of the
// installation token that got it, so the rotation to the next token leaves none to send, and the
// first read on the new token is a full request whose validator is kept under the new generation.
func TestAValidatorDiesWithItsTokenGeneration(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, nil, []byte(`[{"number":7}]`))
	d := grant("grant-a")
	const path = "/repos/acme/widgets/pulls"

	requireSource(t, "the first read", r.read(d, path), http.StatusOK, gatewaywire.SourceGitHub)
	requireSource(t, "its repeat", r.read(d, path), http.StatusOK, gatewaywire.SourceRevalidated)
	generation := r.tokenGeneration(acmeID)
	if kept := r.validatorGenerations(acmeID); !slices.Equal(kept, []int64{generation}) {
		t.Fatalf("validators are kept under generations %v, want the current token's %d alone", kept, generation)
	}

	// Nine minutes before the token's hour ends, the next read rotates it.
	r.clock.Advance(51 * time.Minute)
	requireSource(t, "the first read after the rotation", r.read(d, path), http.StatusOK, gatewaywire.SourceGitHub)
	requireSource(t, "its repeat", r.read(d, path), http.StatusOK, gatewaywire.SourceRevalidated)
	rotated := r.tokenGeneration(acmeID)
	if rotated != generation+1 {
		t.Fatalf("the installation token's generation after the rotation = %d, want %d", rotated, generation+1)
	}
	if kept := r.validatorGenerations(acmeID); !slices.Equal(kept, []int64{rotated}) {
		t.Fatalf("validators after the rotation are kept under generations %v, want the new token's %d alone", kept, rotated)
	}
	charged := 0
	for _, c := range r.callsTo(path) {
		if c.Charged {
			charged++
		}
	}
	if charged != 2 {
		t.Fatalf("GitHub charged %d of the four reads, want 2: one for each token's first", charged)
	}
}

func (r *rig) tokenGeneration(installation int64) int64 {
	r.t.Helper()
	var generation int64
	if err := r.pool.QueryRow(context.Background(), `select generation from gateway.installation_tokens where installation_id = $1`, installation).Scan(&generation); err != nil {
		r.t.Fatalf("read installation %d's token generation: %v", installation, err)
	}
	return generation
}

func (r *rig) validatorGenerations(installation int64) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select distinct generation from gateway.validators where installation_id = $1 order by 1`, installation)
	if err != nil {
		r.t.Fatalf("read installation %d's validators: %v", installation, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var g int64
		if err := rows.Scan(&g); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return out
}

// TestAShaValidatorOutlivesItsTokenGeneration: GitHub answers the validator of a commit's SHA alone
// (Accept: application/vnd.github.sha) with 304 for any token of the installation, so that
// validator is kept across the rotation of the installation token and revalidated on the next.
func TestAShaValidatorOutlivesItsTokenGeneration(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sha := strings.Repeat("9", 40)
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/commits/main", http.StatusOK, nil, []byte(`{"sha":"`+sha+`"}`))
	d := grant("grant-a")
	read := func() answer {
		return r.send(r.gateway, call{method: http.MethodGet, path: "/repos/acme/widgets/commits/main", bearer: r.delegator(), d: &d,
			header: http.Header{"Accept": {"application/vnd.github.sha"}}})
	}

	first := read()
	requireSource(t, "the first read of main's SHA", first, http.StatusOK, gatewaywire.SourceGitHub)
	r.clock.Advance(51 * time.Minute)
	after := read()
	requireSource(t, "a read of main's SHA after the rotation", after, http.StatusOK, gatewaywire.SourceRevalidated)
	if string(first.body) != sha || string(after.body) != sha {
		t.Fatalf("the reads of main's SHA answered %q and %q, want %q", first.body, after.body, sha)
	}
	calls := r.callsTo("/repos/acme/widgets/commits/main")
	if len(calls) != 2 || calls[1].Status != http.StatusNotModified || calls[0].AuthDigest == calls[1].AuthDigest {
		t.Fatalf("GitHub saw %+v, want the second request answered 304 on the rotated token", calls)
	}
}

// TestAPageByRepositoryIDIsScopedByTheRepositorysName: GitHub's next-page links name a repository
// by its id, so a read of /repositories/{id}/... is scoped by the name the gateway's own read of
// that id answers, which the gateway keeps.
func TestAPageByRepositoryIDIsScopedByTheRepositorysName(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.SetRepository("acme", "widgets", 42, true)
	r.github.SetRepository("acme", "gadgets", 43, true)
	widgets := []byte(`[{"number":2}]`)
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, nil, widgets)
	r.github.SetBody(http.MethodGet, "/repos/acme/gadgets/pulls", http.StatusOK, nil, []byte(`[{"number":3}]`))
	d := grant("grant-a", "acme/widgets")

	page := r.read(d, "/repositories/42/pulls?page=2")
	requireSource(t, "page 2 of a repository in scope, by its id", page, http.StatusOK, gatewaywire.SourceGitHub)
	if !bytes.Equal(page.body, widgets) {
		t.Fatalf("page 2 by id answered %s, want %s", page.body, widgets)
	}
	requireRefusal(t, "page 2 of a repository out of scope, by its id", r.read(d, "/repositories/43/pulls?page=2"),
		http.StatusForbidden, gatewaywire.RefusalRepositoryOutOfScope)
	var name string
	if err := r.pool.QueryRow(context.Background(), `select full_name from gateway.repositories where repository_id = 42`).Scan(&name); err != nil || name != "acme/widgets" {
		t.Fatalf("the gateway keeps repository 42 as %q (%v), want acme/widgets", name, err)
	}
}

// TestALogRedirectPassesThrough: a job's log answers 302 to a short-lived blob address; the gateway
// passes the redirect on as GitHub sent it, follows it nowhere and keeps nothing of it.
func TestALogRedirectPassesThrough(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.SetJob("acme", "widgets", 9, "completed", []byte("the job's log\n"))
	const path = "/repos/acme/widgets/actions/jobs/9/logs"

	for i := range 2 {
		got := r.read(grant("grant-a"), path)
		requireSource(t, "a read of the log", got, http.StatusFound, gatewaywire.SourceGitHub)
		if location := got.header.Get("Location"); !strings.HasPrefix(location, r.github.URL()+"/blobs/") {
			t.Fatalf("read %d of the log redirects to %q, want the fake's blob", i+1, location)
		}
	}
	if calls := r.callsTo(path); len(calls) != 2 {
		t.Fatalf("GitHub saw %d requests for the log, want 2: a redirect is never kept", len(calls))
	}
	for _, c := range r.github.Calls() {
		if strings.HasPrefix(c.Path, "/blobs/") {
			t.Fatalf("the gateway followed the log's redirect: %+v", c)
		}
	}
}

// TestAWriteIsNotServed: the gateway serves GET and HEAD alone, and refuses every other method
// before it asks GitHub anything.
func TestAWriteIsNotServed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	d := grant("grant-a")
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		got := r.send(r.gateway, call{method: method, path: "/repos/acme/widgets/issues", bearer: r.delegator(), d: &d})
		requireRefusal(t, method+" of an issue", got, http.StatusMethodNotAllowed, gatewaywire.RefusalMethodNotServed)
	}
	if calls := r.callsTo("/repos/acme/widgets/issues"); len(calls) != 0 {
		t.Fatalf("GitHub saw %+v, want no request for a refused write", calls)
	}
}
