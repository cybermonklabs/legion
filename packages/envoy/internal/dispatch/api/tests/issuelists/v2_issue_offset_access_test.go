//go:build testhooks

package issuelists_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestV2IssueOffsetPageUsesItsSnapshotAccess changes project VAULT, and creates an issue in it,
// after the request read its reader and before its repeatable-read snapshot began. An offset page of
// the ranked list then lists and counts the issues that the reader may read in that snapshot, at the
// places they hold among themselves: without VAULT where it turned private, also after a board move
// puts the first issue of OPEN right above an issue of VAULT, and with VAULT where it turned public.
// A ref= reads the links of that snapshot.
func TestV2IssueOffsetPageUsesItsSnapshotAccess(t *testing.T) {
	t.Parallel()
	const ranked, project = "/api/v2/issues", "/api/v2/projects/VAULT/issues"
	const ref = "example-org/refs#7"
	for _, tc := range []struct {
		name    string
		path    string
		offset  int
		keyed   bool
		moved   bool
		linked  bool
		granted bool
	}{
		{name: "ranked from the start", path: ranked},
		{name: "ranked", path: ranked, offset: 1},
		{name: "ranked past the end", path: ranked, offset: 100},
		{name: "ranked after a board move", path: ranked, moved: true},
		{name: "ranked after a board move at offset 1", path: ranked, offset: 1, moved: true},
		{name: "ranked after a board move at offset 2", path: ranked, offset: 2, moved: true},
		{name: "filtered by key", path: ranked, offset: 1, keyed: true},
		{name: "filtered by ref", path: ranked, offset: 1, linked: true},
		{name: "ranked from the start of a project made public", path: ranked, granted: true},
		{name: "ranked of a project made public", path: ranked, offset: 2, granted: true},
		{name: "project route", path: project, offset: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &holdReadOfTheTest{apitest.HoldConversationStatement{Prefix: "begin isolation level repeatable read"}}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			open := apitest.CreateListedIssues(t, handler, "OPEN", 3)
			vault := apitest.CreateListedIssues(t, handler, "VAULT", 2)
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			if tc.moved {
				moveAboveHiddenIssue(t, handler, open, vault)
			}
			if tc.granted {
				testserver.MakeMessageProjectPrivate(t, deps)
			}
			linkIssue := func(key, link string) {
				apitest.SeedExec(t, database, "link "+key+" to "+ref,
					`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, key, link)
			}

			target := tc.path + "?open=true&sort=rank&limit=100&offset=" + strconv.Itoa(tc.offset)
			readable := open
			switch {
			case tc.keyed:
				readable = []string{open[0], open[2]}
				target += "&key=" + strings.Join(append(slices.Clone(readable), vault[0]), "&key=")
			case tc.linked:
				readable = []string{open[0], open[2]}
				target += "&ref=" + url.QueryEscape(ref)
				linkIssue(open[0], "https://github.com/example-org/refs/issues/7")
				linkIssue(vault[0], "https://github.com/EXAMPLE-ORG/refs/issues/7")
			}
			var late string
			change := func() {
				if tc.granted {
					apitest.AccessWrite(t, deps.Store, "make VAULT public", func(tx pgx.Tx) error {
						_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
						return err
					})
				} else {
					testserver.MakeMessageProjectPrivate(t, deps)
				}
				late = testserver.CreateProjectIssue(t, handler, "VAULT", "Issue created after the change of access", "")
				if tc.linked {
					linkIssue(open[2], "https://github.com/Example-Org/refs/issues/7")
				}
			}
			probe.Before.Store(&change)
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.ReadOfTheTest{}, true)))
			if late == "" {
				t.Fatalf("%s sent no statement that begins a repeatable-read snapshot", target)
			}
			if tc.path == project {
				requireListRefusal(t, target, response, http.StatusNotFound, apicode.ProjectNotFound)
				return
			}

			listed := rankedListKeys(t, handler, "alice")
			if tc.granted {
				readable = listed
			}
			visible := keysAmong(listed, readable)
			if len(visible) != len(readable) || !slices.Contains(listed, late) {
				t.Fatalf("alice's ranked list %v lacks one of %v or %s", listed, readable, late)
			}
			revoked := append(slices.Clone(vault), late)
			if at := max(tc.offset, 1); !tc.granted && at < len(visible) && !hiddenBefore(listed, visible[at], revoked) {
				t.Fatalf("alice's ranked list %v ranks no issue of %v above %s, so a count of them would not move the page", listed, revoked, visible[at])
			}
			want := visible[min(tc.offset, len(visible)):]

			apitest.WantStatus(t, target, response, http.StatusOK)
			page := apitest.DecodeV2IssueListPage(t, response)
			if page.Total == nil {
				t.Fatalf("%s gives no total: %s", target, response.Body.String())
			}
			keys := make([]string, len(page.Items))
			for index, item := range page.Items {
				keys[index] = item.Key
			}
			if *page.Total != len(visible) || !slices.Equal(keys, want) {
				t.Errorf("%s gives the keys %v and the total %d, want %v and %d; alice reads %v, %s created after the change",
					target, keys, *page.Total, want, len(visible), listed, late)
			}
		})
	}
}

func rankedListKeys(t *testing.T, handler http.Handler, login string) []string {
	t.Helper()
	const target = "/api/v2/issues?open=true&sort=rank&limit=100"
	page := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target,
		apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login), http.StatusOK))
	keys := make([]string, len(page.Items))
	for index, item := range page.Items {
		keys[index] = item.Key
	}
	return keys
}

func moveAboveHiddenIssue(t *testing.T, handler http.Handler, open, vault []string) {
	t.Helper()
	before := rankedListKeys(t, handler, "alice")
	openBefore, vaultBefore := keysAmong(before, open), keysAmong(before, vault)
	moved, anchor := openBefore[0], vaultBefore[len(vaultBefore)-1]
	apitest.WantStatus(t, "the board move of "+moved+" above "+anchor,
		apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{
			"rank": map[string]string{"before": anchor},
		}, "alice"), http.StatusOK)
	after := rankedListKeys(t, handler, "alice")
	at := slices.Index(after, moved)
	if at < 1 || at+1 >= len(after) || after[at+1] != anchor || slices.Equal(keysAmong(after, open), openBefore) {
		t.Fatalf("the board move of %s above %s gives the ranked list %v from %v, want it right above %s and another order of %v",
			moved, anchor, after, before, anchor, open)
	}
}

func keysAmong(keys, among []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !slices.Contains(among, key) })
}

func hiddenBefore(listed []string, key string, hidden []string) bool {
	return slices.ContainsFunc(listed[:slices.Index(listed, key)], func(above string) bool { return slices.Contains(hidden, above) })
}
