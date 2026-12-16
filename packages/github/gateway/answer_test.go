package gateway_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// TestTheAnswerKeepsGitHubsHeadersAndStatus: an answer is GitHub's status, body and headers, less
// any Legion- header GitHub's answer held; a live answer carries GitHub's rate-limit headers, and
// an answer the gateway kept carries none, since it moved no counter.
func TestTheAnswerKeepsGitHubsHeadersAndStatus(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	pulls := []byte(`[{"number":11}]`)
	link := `<https://api.github.com/repositories/1001/pulls?page=2>; rel="next"`
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, http.Header{
		"Link":                {link},
		"X-Example-Header":    {"kept"},
		"Legion-Source":       {"forged"},
		"Legion-Gateway-Seen": {"forged"},
	}, pulls)
	missing := []byte(`{"message":"Not Found","documentation_url":"https://docs.github.com/rest"}`)
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/issues/404", http.StatusNotFound, nil, missing)
	d := grant("grant-a")

	live := r.read(d, "/repos/acme/widgets/pulls")
	kept := r.read(d, "/repos/acme/widgets/pulls")
	for _, row := range []struct {
		name      string
		got       answer
		source    gatewaywire.Source
		rateLimit bool
	}{
		{"a live answer", live, gatewaywire.SourceGitHub, true},
		{"a revalidated answer", kept, gatewaywire.SourceRevalidated, false},
	} {
		requireSource(t, row.name, row.got, http.StatusOK, row.source)
		if !bytes.Equal(row.got.body, pulls) {
			t.Errorf("%s's body = %s, want GitHub's %s", row.name, row.got.body, pulls)
		}
		if got := row.got.header.Values("Link"); len(got) != 1 || got[0] != link {
			t.Errorf("%s's Link = %q, want GitHub's %q", row.name, got, link)
		}
		if got := row.got.header.Get("X-Example-Header"); got != "kept" {
			t.Errorf("%s's X-Example-Header = %q, want GitHub's \"kept\"", row.name, got)
		}
		if got := row.got.header.Values(gatewaywire.SourceHeader); len(got) != 1 {
			t.Errorf("%s says Legion-Source %q, want the gateway's alone", row.name, got)
		}
		if got := row.got.header.Get("Legion-Gateway-Seen"); got != "" {
			t.Errorf("%s passes GitHub's Legion-Gateway-Seen %q, want no Legion- header of GitHub's", row.name, got)
		}
		for _, name := range []string{"X-Ratelimit-Limit", "X-Ratelimit-Remaining", "X-Ratelimit-Used", "X-Ratelimit-Reset", "X-Ratelimit-Resource"} {
			if got := row.got.header.Get(name); (got != "") != row.rateLimit {
				t.Errorf("%s's %s = %q, want it present %t", row.name, name, got, row.rateLimit)
			}
		}
	}

	notFound := r.read(d, "/repos/acme/widgets/issues/404")
	requireSource(t, "a read GitHub answers 404", notFound, http.StatusNotFound, gatewaywire.SourceGitHub)
	if !bytes.Equal(notFound.body, missing) {
		t.Errorf("the 404's body = %s, want GitHub's %s", notFound.body, missing)
	}

	head := r.send(r.gateway, call{method: http.MethodHead, path: "/repos/acme/widgets/pulls", bearer: r.delegator(), d: &d})
	requireSource(t, "a HEAD of the pull requests", head, http.StatusOK, gatewaywire.SourceGitHub)
	if len(head.body) != 0 || !strings.Contains(head.header.Get("Content-Type"), "json") {
		t.Errorf("the HEAD answered a body of %d bytes and Content-Type %q, want none and GitHub's JSON type", len(head.body), head.header.Get("Content-Type"))
	}
}
