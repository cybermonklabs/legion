//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

type pagedFile struct {
	number, minute int
	project        string
}

func (file pagedFile) id() string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", file.number) }

// TestTheListOfArtifactsIsReadWholeByItsNextPages holds the one order of the list of artifacts to the check of
// TestEachDeclaredListIsReadWholeByItsNextPages, which walks the lists that name their orders in sort=.
func TestTheListOfArtifactsIsReadWholeByItsNextPages(t *testing.T) {
	t.Parallel()
	for _, fault := range pageFaults(pagedArtifacts(t), artifacts.ByCreation.Name, artifacts.ByCreation.Fixed) {
		t.Error(fault)
	}
}

// pagedArtifacts is the list of artifacts by their ids, which names files of a project that Bob reads and
// one of a project that he does not.
func pagedArtifacts(t *testing.T) pagedList {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	for _, project := range []string{"PAGE", "VAULT"} {
		apitest.SeedExec(t, database, "project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	first, last, hidden := pagedFile{5, 0, "PAGE"}, pagedFile{90, 9, "PAGE"}, pagedFile{23, 2, "VAULT"}
	files := []pagedFile{hidden, {10, 1, "PAGE"}, {21, 2, "PAGE"}, {22, 2, "PAGE"}, {24, 2, "PAGE"}, {30, 3, "PAGE"}, {40, 4, "PAGE"}}
	ids := make([]string, 0, len(files)+2)
	for _, file := range append([]pagedFile{first, last}, files...) {
		ids = append(ids, file.id())
	}
	put := func(file pagedFile) {
		t.Helper()
		apitest.SeedExec(t, database, "file "+file.id(), `
			insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
			values ($1, $2, $3, $3, 'file', '{"kind":"user","id":"alice"}', $4)
			on conflict (id) do nothing`,
			file.id(), file.project, fmt.Sprintf("file-%d", file.number), time.Date(2026, 12, 1, 9, file.minute, 0, 0, time.UTC))
	}
	leave := func(id string) {
		t.Helper()
		apitest.SeedExec(t, database, id+" leaves", `delete from artifacts where id = $1`, id)
	}
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}
	return pagedList{
		target: "/api/v2/artifacts?ids=" + strings.Join(ids, ","), id: "id", hidden: hidden.id(), unsorted: true,
		send: as("bob"), sendAll: as("alice"), leave: leave,
		seed: func() {
			leave(first.id())
			leave(last.id())
			for _, file := range files {
				put(file)
			}
		},
		join: func(atStart bool) {
			if atStart {
				put(first)
			} else {
				put(last)
			}
		},
		change: map[string]func(string, bool){"name": func(id string, toStart bool) {
			name := "zz"
			if toStart {
				name = "aa"
			}
			apitest.SeedExec(t, database, "the name of "+id, `update artifacts set name = $2 where id = $1`, id, name)
		}},
	}
}
