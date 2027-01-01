//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	pagedIssueKey     = "PAGE-1"
	pagedSession      = "s-paged-files"
	ofOneDocument     = "a reader sees every version of one document or none"
	ofOneIssue        = "a reader sees every document of one issue or none"
	ofOneProject      = "a reader sees every document of one project or none"
	ofOneConversation = "a reader sees every file of one conversation or none"
)

var pagedStart = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

type pagedRow struct {
	number, minute int
	project        string
}

var (
	pagedRows = []pagedRow{{10, 1, "PAGE"}, {21, 2, "PAGE"}, {22, 2, "PAGE"}, {24, 2, "PAGE"}, {30, 3, "PAGE"}, {40, 4, "PAGE"}}
	firstRow  = pagedRow{5, 0, "PAGE"}
	lastRow   = pagedRow{90, 9, "PAGE"}
	hiddenRow = pagedRow{23, 2, "VAULT"}
)

func (row pagedRow) id() string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", row.number) }

type pagedDocuments struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	deps     core.Deps
}

func newPagedDocuments(t *testing.T) pagedDocuments {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, nil)
	for _, project := range []string{"PAGE", "VAULT"} {
		apitest.SeedExec(t, database, "project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	apitest.SeedExec(t, database, "issue "+pagedIssueKey, `
		insert into issues (key, project_key, number, title, status, rank, created_by)
		values ($1, 'PAGE', 1, $1, 'todo', 'a', '{"kind":"user","id":"alice"}'::jsonb)`, pagedIssueKey)
	apitest.SeedSession(t, database, pagedSession, "PAGE")
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	return pagedDocuments{t: t, handler: handler, database: database, deps: deps}
}

func (world pagedDocuments) as(login string) func(string) *httptest.ResponseRecorder {
	return func(target string) *httptest.ResponseRecorder {
		world.t.Helper()
		return apitest.DispatchRequest(world.t, world.handler, http.MethodGet, target, nil, login)
	}
}

func (world pagedDocuments) exec(what, sql string, args ...any) {
	world.t.Helper()
	apitest.SeedExec(world.t, world.database, what, sql, args...)
}

func (world pagedDocuments) putFile(row pagedRow, issue, session string) {
	world.t.Helper()
	project := row.project
	if session != "" {
		project = ""
	}
	world.exec("file "+row.id(), `
		insert into artifacts (id, project_key, issue_key, session_id, slug, name, kind, created_by, created_at)
		values ($1, nullif($2, ''), nullif($3, ''), nullif($4, ''), $5, $5, 'file', '{"kind":"user","id":"alice"}', $6)
		on conflict (id) do update set name = excluded.name`,
		row.id(), project, issue, session, fmt.Sprintf("file-%d", row.number), pagedStart.Add(time.Duration(row.minute)*time.Minute))
}

func (world pagedDocuments) list(target, noHidden string, rows []pagedRow, put func(pagedRow), leave func(string)) pagedList {
	list := pagedList{
		target: target, id: "id", noHidden: noHidden,
		send: world.as("bob"), sendAll: world.as("alice"), leave: leave,
		seed: func() {
			leave(firstRow.id())
			leave(lastRow.id())
			for _, row := range rows {
				put(row)
			}
		},
		join: func(first bool) {
			if first {
				put(firstRow)
			} else {
				put(lastRow)
			}
		},
	}
	if noHidden == "" {
		list.hidden = hiddenRow.id()
	}
	return list
}

func pagedArtifacts(target, noHidden, issue, session string) func(t *testing.T) pagedList {
	return func(t *testing.T) pagedList {
		t.Helper()
		world := newPagedDocuments(t)
		put := func(row pagedRow) { world.putFile(row, issue, session) }
		leave := func(id string) { world.exec(id+" leaves", `delete from artifacts where id = $1`, id) }
		rows := pagedRows
		if noHidden == "" {
			rows = append([]pagedRow{hiddenRow}, rows...)
		}
		list := world.list(target, noHidden, rows, put, leave)
		list.change = map[string]func(string, bool){"name": func(id string, toStart bool) {
			name := "zz"
			if toStart {
				name = "aa"
			}
			world.exec("the name of "+id, `update artifacts set name = $2 where id = $1`, id, name)
		}}
		return list
	}
}

func pagedArtifactIDs() string {
	ids := firstRow.id() + "," + lastRow.id() + "," + hiddenRow.id()
	for _, row := range pagedRows {
		ids += "," + row.id()
	}
	return ids
}

func pagedVersions(t *testing.T) pagedList {
	t.Helper()
	world := newPagedDocuments(t)
	document := pagedRow{number: 1, project: "PAGE"}
	world.putFile(document, "", "")
	named := func(row pagedRow) string { return fmt.Sprintf("version %d", row.number) }
	put := func(row pagedRow) {
		world.exec(named(row), `
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, summary, created_at)
			values ($1, $2, 'x', 'text/plain', 1, $3, '[{"kind":"user","id":"alice"}]', $3, $4)
			on conflict (artifact_id, number) do nothing`, document.id(), row.number, named(row), pagedStart)
	}
	leave := func(name string) {
		world.exec(name+" leaves", `delete from artifact_versions where artifact_id = $1 and summary = $2`, document.id(), name)
	}
	list := world.list("/api/v2/artifacts/"+document.id()+"/versions", ofOneDocument, pagedRows, put, leave)
	list.id = "summary"
	list.seed = func() {
		leave(named(firstRow))
		leave(named(lastRow))
		for _, row := range pagedRows {
			put(row)
		}
	}
	return list
}

// pagedDefinitions are Bob's definitions, the newest first, one of them of a document in the project VAULT.
// The reader of every row is Bob while that project is public.
func pagedDefinitions(target string) func(t *testing.T) pagedList {
	return func(t *testing.T) pagedList {
		t.Helper()
		world := newPagedDocuments(t)
		for project, number := range map[string]int{"PAGE": 1, "VAULT": 2} {
			world.putFile(pagedRow{number: number, project: project}, "", "")
		}
		put := func(row pagedRow) {
			document := pagedRow{number: 1}
			if row.project == "VAULT" {
				document.number = 2
			}
			world.exec("definition "+row.id(), `
				insert into definitions (id, person, artifact_id, words, created_at) values ($1, 'bob', $2, '{gate}', $3)
				on conflict (id) do nothing`, row.id(), document.id(), pagedStart.Add(-time.Duration(row.minute)*time.Minute))
		}
		leave := func(id string) { world.exec(id+" leaves", `delete from definitions where id = $1`, id) }
		list := world.list(target, "", append([]pagedRow{hiddenRow}, pagedRows...), put, leave)
		list.sendAll = func(target string) *httptest.ResponseRecorder {
			t.Helper()
			world.show(model.ProjectPublic)
			defer world.show(model.ProjectPrivate)
			return list.send(target)
		}
		return list
	}
}

func (world pagedDocuments) show(visibility string) {
	world.t.Helper()
	apitest.AccessWrite(world.t, world.database, "make VAULT "+visibility, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(world.t.Context(), tx, world.deps.Events, "VAULT", visibility, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}
