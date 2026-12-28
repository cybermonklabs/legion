package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestASourceTellsNothingOfAHiddenPullRequestsBranch(t *testing.T) {
	t.Parallel()
	requireRelationshipSnapshotDatabase(t)
	const (
		headed, unopened, readable = "hidden-work", "legion/LINKHIDE-1-next", "release"
		closedOnly                 = "work-in-closed"
	)
	rig := newLinkingRig(t)
	rig.github.branches = map[string][]string{}
	for _, branch := range []string{"main", headed, unopened, readable} {
		rig.github.branches[linkingOpenRepo+":"+branch] = []string{unpushedCommit}
	}
	rig.github.branches[linkingClosedRepo+":main"] = []string{unpushedCommit}
	rig.github.branches[linkingClosedRepo+":"+closedOnly] = []string{unpushedCommit}
	seedExec(t, rig.database, "the hidden project's repository", `update projects set default_repo = $1 where key = 'LINKHIDE'`, linkingClosedRepo)
	for number, branch := range map[int]string{51: headed, 52: "main"} {
		rig.storeRead(t, linkingOpenRepo, number, "", rig.hidden)
		seedExec(t, rig.database, "the pull request's branch", `update pull_request_heads set head_ref = $1 where repo = $2 and number = $3`,
			branch, linkingOpenRepo, number)
	}
	rig.settleClaims(t)

	routes := []struct{ name, path, table string }{
		{"v1 architecture source", "/api/v1/projects/LINKOPEN/architecture-sources/", "architecture_sources"},
		{"v2 architecture source", "/api/v2/projects/LINKOPEN/architecture-sources/", "architecture_sources"},
		{"v1 spec source", "/api/v1/projects/LINKOPEN/spec-sources/", "spec_sources"},
	}
	stored := func(t *testing.T) (rows string) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select concat((select count(*) from architecture_sources), ' ', (select count(*) from spec_sources), ' ',
			(select count(*) from events where type in ('settings.architecture_source.updated', 'settings.spec_source.updated')))`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	taken := func(t *testing.T, login, repo string, branches ...string) {
		t.Helper()
		for _, route := range routes {
			for _, branch := range branches {
				before := stored(t)
				requireTaken(t, fmt.Sprintf("%s: %s names %s of %s", route.name, login, branch, repo),
					rig.send(t, http.MethodPut, route.path+repo, map[string]any{"branch": branch}, login), http.StatusOK)
				if stored(t) == before {
					t.Errorf("%s: %s of %s, which %s named, left no source and no event", route.name, branch, repo, login)
				}
			}
			seedExec(t, rig.database, "take the source away again", `delete from `+route.table)
		}
	}
	missing := func(t *testing.T, login, branch string) {
		t.Helper()
		for _, route := range routes {
			before, first := stored(t), len(rig.github.requests())
			refused := rig.send(t, http.MethodPut, route.path+linkingOpenRepo, map[string]any{"branch": branch}, login)
			want := fmt.Sprintf("the branch does not exist: %s on %s", branch, linkingOpenRepo)
			if code, text := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "SOURCE_ACCESS" || text != want {
				t.Errorf("%s: %s names %s: %d %s, want 409 SOURCE_ACCESS %q", route.name, login, branch, refused.Code, refused.Body, want)
			}
			if after := stored(t); after != before {
				t.Errorf("%s: the refused source left %s sources and events, want %s", route.name, after, before)
			}
			lookups := 0
			for _, request := range rig.github.requests()[first:] {
				if !strings.Contains(request, "/git/ref/heads/") {
					continue
				}
				lookups++
				if strings.HasSuffix(request, "/"+branch) != (branch == "absent") {
					t.Errorf("%s: %s named %s and GitHub was asked %s", route.name, login, branch, request)
				}
			}
			if lookups != 1 {
				t.Errorf("%s: %s named %s and GitHub was asked for %d branches, want 1", route.name, login, branch, lookups)
			}
		}
	}

	t.Run("while every project is public", func(t *testing.T) {
		taken(t, accessFull, linkingOpenRepo, headed, unopened, readable, "main")
		missing(t, accessFull, "absent")
	})
	rig.makePrivate(t, "LINKHIDE")
	rig.settleClaims(t)
	t.Run("a member of the hidden project", func(t *testing.T) {
		taken(t, accessOwner, linkingOpenRepo, headed, unopened, readable, "main")
		missing(t, accessOwner, "absent")
	})
	t.Run("a member outside the hidden project", func(t *testing.T) {
		missing(t, accessFull, "absent")
		missing(t, accessFull, headed)
		missing(t, accessFull, unopened)
		taken(t, accessFull, linkingOpenRepo, readable, "main")
		// Naming a repository opens it, so only the branch is judged.
		taken(t, accessFull, linkingClosedRepo, "main", closedOnly)
	})
}
