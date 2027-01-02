//go:build testhooks

package issues_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	unusualDiff    = "https://github.com/acme/web/pull/12.diff"
	unusualAPI     = "https://api.github.com/repos/acme/web/pulls/12"
	storedDiff     = "https://github.com/acme/web/pull/12#https://github.com/acme/web/pull/12.diff"
	storedAPI      = "https://github.com/acme/web/pull/12#https://api.github.com/repos/acme/web/pulls/12"
	unusualSentOn  = "https://patch-diff.githubusercontent.com/raw/acme/web/pull/12.diff"
	storedSentOn   = "https://github.com/acme/web/pull/12#" + unusualSentOn
	unusualEncoded = "https://vscode.dev/g%69thub/acme/web/pull/13"
	storedEncoded  = "https://github.com/acme/web/pull/13#https://vscode.dev/g%2569thub/acme/web/pull/13"
	storedDiffToo  = "https://github.com/acme/web/pull/12/#https://github.com/acme/web/pull/12.diff"
)

func linksOf(urls ...string) []model.ExternalLink {
	links := make([]model.ExternalLink, len(urls))
	for i, url := range urls {
		links[i] = model.ExternalLink{URL: url, Kind: "url"}
	}
	return links
}

// TestAWriteStoresAnUnusualLinkBehindItsUsualAddress: the same typed link is stored once, however often it is saved,
// also beside its stored form, as the dispatch command sends it. Two issues keep two forms of one address. The same
// typed link of another issue is refused, and the usual address is not.
func TestAWriteStoresAnUnusualLinkBehindItsUsualAddress(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "LINK", 3)
	patch := func(key string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice")
	}
	requireStored := func(key string, sent, want []model.ExternalLink) {
		t.Helper()
		if response := patch(key, map[string]any{"external_links": sent}); response.Code != http.StatusOK {
			t.Fatalf("link %v from %s: %d %s, want 200", sent, key, response.Code, response.Body)
		}
		if got := apitest.ReadIssue(t, handler, key, "alice").ExternalLinks; !slices.Equal(got, want) {
			t.Errorf("%s, sent %v, stores %v, want %v", key, sent, got, want)
		}
	}
	stored := []model.ExternalLink{{URL: storedDiff, Kind: "github_pr"}}
	requireStored(keys[0], []model.ExternalLink{{URL: unusualDiff, Kind: "github_pr"}}, stored)
	requireStored(keys[0], []model.ExternalLink{{URL: unusualDiff, Kind: "github_pr"}}, stored)
	requireStored(keys[0], append(slices.Clone(stored), model.ExternalLink{URL: unusualDiff}), stored)
	requireStored(keys[0], []model.ExternalLink{{URL: unusualDiff}, stored[0]}, stored)
	requireStored(keys[1], linksOf(unusualAPI), linksOf(storedAPI))

	taken := patch(keys[2], map[string]any{"external_links": linksOf(unusualDiff)})
	if code, text := testserver.RefusalOf(t, taken); taken.Code != http.StatusConflict || code != "EXTERNAL_LINK_TAKEN" || text != storedDiff+" is already linked from "+keys[0] {
		t.Errorf("the same typed link from %s: %d %s %q, want 409 EXTERNAL_LINK_TAKEN naming %s", keys[2], taken.Code, code, text, keys[0])
	}
	requireStored(keys[2], linksOf("https://github.com/acme/web/pull/12"), linksOf("https://github.com/acme/web/pull/12"))
}

// TestAClosedIssueWithAnOlderUnusualLinkLosesAnotherLink: a link that stood before the repair is no new link when a save
// names it, as it stands or in its stored form, so a closed issue can still remove another one. A new link is refused.
func TestAClosedIssueWithAnOlderUnusualLinkLosesAnotherLink(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.CreateListedIssues(t, handler, "LINK", 2)
	for i, kept := range []string{unusualDiff, storedDiff} {
		key := keys[i]
		for _, url := range []string{unusualDiff, unusualAPI} {
			apitest.SeedExec(t, database, "link "+url, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, key, url)
		}
		patch := func(what string, fields map[string]any, want int) {
			t.Helper()
			if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"); response.Code != want {
				t.Errorf("%s: %d %s, want %d", what, response.Code, response.Body, want)
			}
		}
		patch("close "+key, map[string]any{"status": "done"}, http.StatusOK)
		patch("add a link to it", map[string]any{"external_links": linksOf(kept, unusualAPI, "https://github.com/acme/web/pull/13.diff")}, http.StatusConflict)
		patch("keep "+kept+" alone", map[string]any{"external_links": linksOf(kept)}, http.StatusOK)
		if got := apitest.ReadIssue(t, handler, key, "alice").ExternalLinks; !slices.Equal(got, linksOf(storedDiff)) {
			t.Errorf("%s keeps %v, want %s alone", key, got, storedDiff)
		}
		apitest.SeedExec(t, database, "no link", `delete from issue_external_links`)
	}
}

func storedLinksOf(t *testing.T, database *store.Store) map[string]model.ExternalLink {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select issue_key, url, kind from issue_external_links order by url`)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]model.ExternalLink{}
	var key, url, kind string
	if _, err := pgx.ForEachRow(rows, []any{&key, &url, &kind}, func() error {
		stored[key+" "+url] = model.ExternalLink{URL: url, Kind: kind}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return stored
}

// TestTheStoredLinksAreRewrittenOnceNoOlderServerServes: while a server of another build serves, which can still store
// an unusual link as it is typed, every link stays. After it has ended, each unusual link gets the address that a write
// stores, with its kind, and each other link stays. A link whose new address another issue got meanwhile is kept too,
// with a slash behind the number. A second pass changes nothing.
func TestTheStoredLinksAreRewrittenOnceNoOlderServerServes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.CreateListedIssues(t, handler, "LINK", 2)
	seeded := [][3]string{
		{keys[0], unusualDiff, "github_pr"},
		{keys[0], unusualAPI, "url"},
		{keys[0], unusualSentOn, "url"},
		{keys[0], unusualEncoded, "url"},
		{keys[0], "https://github.com/acme/web/pull/12/files", "url"},
		{keys[0], "https://example.com/acme/web/pull/12.diff", "url"},
		{keys[1], storedDiff, "url"},
	}
	before := map[string]model.ExternalLink{}
	for _, row := range seeded {
		apitest.SeedExec(t, database, "link "+row[1], `insert into issue_external_links (issue_key, url, kind) values ($1, $2, $3)`, row[0], row[1], row[2])
		before[row[0]+" "+row[1]] = model.ExternalLink{URL: row[1], Kind: row[2]}
	}
	older, err := processes.Register(t.Context(), database.Pool, processes.Instance{Commit: "older", SigningKeys: []string{"the key of an older build"}}, nil)
	if err != nil {
		t.Fatalf("register a server of an older build: %v", err)
	}
	pass := func(wantRewritten int, wantDone bool, want map[string]model.ExternalLink) {
		t.Helper()
		rewritten, done, err := usecases.RewriteLinks(t.Context(), database.Pool, "newer")
		if err != nil || rewritten != wantRewritten || done != wantDone {
			t.Errorf("the pass rewrote %d links, done %t, %v; want %d, %t and no error", rewritten, done, err, wantRewritten, wantDone)
		}
		if got := storedLinksOf(t, database); !maps.Equal(got, want) {
			t.Errorf("the links are\n%v, want\n%v", got, want)
		}
	}
	pass(0, false, before)

	processestest.AgeHeartbeat(t, database, older.ID, 2*processes.LiveWindow)
	after := maps.Clone(before)
	delete(after, keys[0]+" "+unusualDiff)
	delete(after, keys[0]+" "+unusualAPI)
	delete(after, keys[0]+" "+unusualSentOn)
	delete(after, keys[0]+" "+unusualEncoded)
	after[keys[0]+" "+storedEncoded] = model.ExternalLink{URL: storedEncoded, Kind: "url"}
	after[keys[0]+" "+storedSentOn] = model.ExternalLink{URL: storedSentOn, Kind: "url"}
	after[keys[0]+" "+storedDiffToo] = model.ExternalLink{URL: storedDiffToo, Kind: "github_pr"}
	after[keys[0]+" "+storedAPI] = model.ExternalLink{URL: storedAPI, Kind: "url"}
	pass(4, true, after)
	pass(0, true, after)
}
