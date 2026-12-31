//go:build testhooks

package access_test

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAPrivateProjectIsHiddenWithRowSecurityOffAndOn: alice owns both private projects, carol is on their lists, and bob, a
// full member too, is on neither. While row security is off, the server's own checks alone hide the projects from bob: his
// transaction reads every row, also while half the rows of each project have no keys. One control has the policies judge
// those rows: they give each full member a row without a project, so bob's transaction still reads the private ones among
// them. The other has public.dispatch_privacy_active, which the server's own checks ask, follow the switch.
func TestAPrivateProjectIsHiddenWithRowSecurityOffAndOn(t *testing.T) {
	t.Parallel()
	const bob, carol = "bob", "carol@example.com"
	ctx := t.Context()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	projects := []string{"FIRST", "SECOND", "PUBLIC"}
	apitest.CreateTestProject(t, handler, projects...)
	issues, shown := map[string]string{}, map[string]map[string][]string{}
	for _, project := range projects {
		issue := testserver.CreateProjectIssue(t, handler, project, "Work of "+project, "")
		path := "/api/v1/issues/" + issue
		issues[project], shown[project] = issue, map[string][]string{path: {"Work of " + project}}
		show := func(list, read, word string) {
			shown[project][path+list] = append(shown[project][path+list], word)
			shown[project][read] = []string{word}
		}
		for _, remark := range []string{"First", "Second", "Third", "Fourth"} {
			words := remark + " remark of " + project
			show("/comments", "/api/v1/comments/"+apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": words}, "alice").ID, words)
		}
		document := "notes-of-" + strings.ToLower(project) + ".md"
		show("/artifacts", "/api/v1/artifacts/"+apitest.UploadDocument(t, handler, path, document, "# Notes").Artifact.ID, document)
		question := "Is the work of " + project + " ready?"
		show("/asks", "/api/v1/asks/"+testserver.OpenAskAs(t, handler, issue, "asker", question), question)
		message := apitest.DispatchRequest(t, handler, http.MethodPost, path+"/messages", map[string]any{"body": "Message of " + project}, "alice")
		if message.Code != http.StatusCreated {
			t.Fatalf("send a message on %s: %d %s", issue, message.Code, message.Body.String())
		}
		show("/messages", "/api/v1/messages/"+apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, message).ID, "Message of "+project)
		testserver.SeedMember(t, database, deps, carol, "full", project)
	}
	testserver.SeedMember(t, database, deps, bob, "full", "")

	makePrivate := func(project string) {
		t.Helper()
		by := model.Actor{Kind: "user", ID: "alice"}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := access.LockForAccessWrite(ctx, tx, project, "", ""); err != nil {
				return err
			}
			if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, by.ID, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, deps.Events, project, model.ProjectPrivate, by)
			return err
		}); err != nil {
			t.Fatalf("make %s private with row security off: %v", project, err)
		}
	}
	get := func(path, login string) (status int, body string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		return response.Code, response.Body.String()
	}
	reads := func(when, login, project string) {
		t.Helper()
		for path, words := range shown[project] {
			status, body := get(path, login)
			if lacking := slices.DeleteFunc(slices.Clone(words), func(word string) bool { return strings.Contains(body, word) }); status != http.StatusOK || len(lacking) != 0 {
				t.Errorf("%s, %s's read of %s answers %d and lacks %q: %s", when, login, path, status, lacking, body)
			}
		}
	}
	hides := func(when string, hidden ...string) {
		t.Helper()
		_, missing := get("/api/v1/issues/FIRST-999", bob)
		for _, project := range projects {
			reads(when, carol, project)
			if !slices.Contains(hidden, project) {
				reads(when, bob, project)
				continue
			}
			for path, words := range shown[project] {
				status, body := get(path, bob)
				if status != http.StatusNotFound || slices.ContainsFunc(words, func(word string) bool { return strings.Contains(body, word) }) {
					t.Errorf("%s, bob's read of %s answers %d %s, want 404 and none of %q", when, path, status, body, words)
				}
			}
			want := strings.ReplaceAll(missing, "FIRST-999", issues[project])
			if _, body := get("/api/v1/issues/"+issues[project], bob); body != want {
				t.Errorf("%s, bob's read of %s answers %s, want the words for an issue that does not exist: %s", when, issues[project], body, want)
			}
		}
	}
	owner := database.Pool.Config().ConnConfig.User
	works := func(when string, roles []string, bobReads int) {
		t.Helper()
		for step, want := range roles {
			for reader, sees := range map[string][]string{carol: projects, bob: {"PUBLIC"}} {
				var role string
				var private, public int
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if err := store.SetViewer(ctx, tx, store.Viewer{Person: reader, Sees: sees, Open: true}); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `select set_config('role', public.dispatch_role_for_build($1), true)`, step+1); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `select current_user::text, count(*) filter (where issue_key = $1), count(*) filter (where issue_key = $2) from comments`,
						issues["FIRST"], issues["PUBLIC"]).Scan(&role, &private, &public)
				}); err != nil {
					t.Fatalf("%s, a transaction of %s for a build of step %d: %v", when, reader, step+1, err)
				}
				wantPrivate := bobReads
				if reader == carol {
					wantPrivate = 4
				}
				if role != want || private != wantPrivate || public != 4 {
					t.Errorf("%s, a transaction of %s for a build of step %d works as %s and reads %d private and %d public remarks, want %s, %d and 4",
						when, reader, step+1, role, private, public, want, wantPrivate)
				}
			}
		}
	}
	off, on := []string{owner, store.OpenRole}, []string{store.RequestRole, store.RequestRole}

	withoutKeys := func(when string, want int64) {
		t.Helper()
		for _, project := range projects {
			if without := apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1 and project_key is null`, issues[project]); without != want {
				t.Errorf("%s %d of the 4 remarks of %s have no project, want %d", when, without, project, want)
			}
		}
	}
	turnOff := func() {
		t.Helper()
		if limited, err := database.TurnRowSecurityOff(ctx); err != nil || len(limited) != 0 {
			t.Errorf("turning row security off beside two private projects = %q, %v, want it off", limited, err)
		}
	}

	makePrivate("FIRST")
	works("with FIRST private and row security off", off, 4)
	hides("with FIRST private and row security off", "FIRST")
	makePrivate("SECOND")
	works("with both private and row security off", off, 4)
	hides("with both private and row security off", "FIRST", "SECOND")

	storetest.TakeHalfTheKeysAway(t, database)
	withoutKeys("before the key fill", 2)
	works("with half the rows without keys", off, 4)
	hides("with half the rows without keys", "FIRST", "SECOND")
	storetest.TurnRowSecurityOn(t, database)
	works("control: with half the rows without keys under the policies", on, 2)
	turnOff()

	apitest.SeedExec(t, database, "the start of the key fill", `update key_fill_control set paused = false, duty = 1`)
	if err := database.FillKeysInBackground(ctx, slog.New(slog.DiscardHandler), clock.Real(), func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
		t.Errorf("the key fill beside two private projects: %v", err)
	}
	withoutKeys("after the key fill", 0)
	works("after the key fill", off, 4)
	hides("after the key fill", "FIRST", "SECOND")

	storetest.TurnRowSecurityOn(t, database)
	works("once row security is on", on, 0)
	hides("once row security is on", "FIRST", "SECOND")
	turnOff()
	works("once row security is off again", off, 4)
	hides("once row security is off again", "FIRST", "SECOND")

	apitest.SeedExec(t, database, "have the condition of the server's own checks follow the switch", `
		alter function public.dispatch_privacy_active() rename to dispatch_privacy_active_of_projects;
		create function public.dispatch_privacy_active() returns boolean language sql stable security definer
			as $$ select public.dispatch_privacy_active_of_projects() and exists (select from public.row_security_switch where turned_on_at is not null) $$`)
	reads("control: with a condition that follows the switch, so that nothing else hides it while row security is off", bob, "FIRST")
}
