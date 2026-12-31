//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func goingReplayReaderForTest(t *testing.T, q store.Queryer, who model.Actor) (context.Context, model.Actor) {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), q, who)
	if err != nil {
		t.Fatal(err)
	}
	who.Viewer = &viewer
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: viewer.Person, Session: viewer.Session,
		Sees: viewer.Sees, Open: viewer.Open, HeldTo: viewer.HeldTo})
	return ctx, who
}

func TestGoingReplayMountedSurfacesKeepCompleteEvidenceAndCredentialRestrictions(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "alice", "full", "")
	testserver.SeedMember(t, database, deps, "bob@example.com", "full", "")
	issue := apitest.CreateInteractionIssue(t, handler, "EVID", "evidence issue", "evidence document")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "private evidence comment"}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "private evidence message"}, "alice")
	const words = "complete saved answer"
	run := func(t *testing.T, arm, kind, id string) string {
		t.Helper()
		question, err := api.ServerRecordGoingRequestForTest(served, store.WithSystemWork(t.Context()), model.BrowserActor("bob@example.com").Recorded(), "", "all inputs")
		if err != nil {
			t.Fatal(err)
		}
		switch arm {
		case "source":
			_, err = database.Pool.Exec(t.Context(), `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`, question.ID, kind, id)
		case "item":
			_, err = api.AppendGoingEventForTest(t.Context(), database.Pool, question.ID, going.Item(going.Hit{Kind: kind, ID: id, Title: "protected identity"}))
		case "post":
			_, err = database.Pool.Exec(t.Context(), `insert into going_request_posts (request_id, comment_id, message_id)
				values ($1, case when $2::text = 'comment' then $3::uuid end, case when $2::text = 'message' then $3::uuid end)`, question.ID, kind, id)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text(words), going.End(3, 0)} {
			if _, err := api.AppendGoingEventForTest(t.Context(), database.Pool, question.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		return question.ID
	}
	read := func(t *testing.T, id string, want bool) {
		t.Helper()
		address := "references?from=" + url.QueryEscape("dispatch://interaction/"+id)
		for _, target := range []string{"/api/v1/" + address, "/api/v2/" + address, "/api/v2/going-requests/" + id + "/stream"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob@example.com")
			if !want && response.Code == http.StatusNotFound {
				continue
			}
			apitest.WantStatus(t, "replay surface", response, http.StatusOK)
			body := response.Body.String()
			withdrawn := strings.Contains(body, "ANSWER_WITHDRAWN") || !strings.Contains(body, `"frames"`) && target != "/api/v2/going-requests/"+id+"/stream"
			if strings.Contains(body, words) != want || withdrawn == want {
				t.Fatalf("%s readable=%t: %s", target, want, body)
			}
		}
	}
	for _, one := range []struct{ arm, kind, id string }{
		{"source", "issue", issue.Key}, {"source", "document", issue.PrimaryArtifactID},
		{"item", "issue", issue.Key}, {"post", "comment", comment.ID}, {"post", "message", message.ID},
	} {
		t.Run(one.arm+"/"+one.kind, func(t *testing.T) {
			t.Cleanup(func() {
				apitest.SeedExec(t, database, "restore source after the arm", `update projects set visibility='public' where key='EVID'`)
			})
			id := run(t, one.arm, one.kind, one.id)
			read(t, id, true)
			apitest.SeedExec(t, database, "deny only the retained source", `update projects set visibility='private', owner='alice' where key='EVID'`)
			read(t, id, false)
			apitest.SeedExec(t, database, "restore source access", `update projects set visibility='public' where key='EVID'`)
			id = run(t, one.arm, one.kind, one.id)
			read(t, id, true)
		})
	}
	apitest.CreateTestProject(t, handler, "VAULT")
	for _, one := range []struct{ kind, id string }{
		{"unknown", issue.Key}, {"document", "bad-uuid"}, {"issue", "EVID-404"},
	} {
		t.Run("denied/"+one.kind+"/"+one.id, func(t *testing.T) {
			t.Cleanup(func() {
				apitest.SeedExec(t, database, "make every project public again", `update projects set visibility = 'public' where key = 'VAULT'`)
				testserver.SeedMember(t, database, deps, "bob@example.com", "full", "")
			})
			id := run(t, "source", one.kind, one.id)
			read(t, id, false)
			testserver.SeedMember(t, database, deps, "bob@example.com", "restricted", "EVID")
			read(t, id, false)
			testserver.SeedMember(t, database, deps, "bob@example.com", "full", "")
			apitest.SeedExec(t, database, "another project is private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
			read(t, id, false)
		})
	}
	t.Run("source free", func(t *testing.T) {
		read(t, run(t, "none", "", ""), true)
	})
	id := run(t, "source", "issue", issue.Key)
	for _, login := range []string{"alice", ""} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil, login)
		if response.Code == http.StatusOK || strings.Contains(response.Body.String(), words) {
			t.Fatalf("other credential %q read %d %s", login, response.Code, response.Body)
		}
	}
	requests := storetest.Request(t, database)
	ctx, reader := goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob@example.com"))
	ctx = store.WithOwnerRules(ctx, "missing owner declaration", []store.OwnerRule{store.OwnerReadsAccess})
	if visible, err := refs.ShortCardSourcesReadable(ctx, requests.Pool, reader, id); visible || !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared evidence operation visible=%t error=%v", visible, err)
	}
}

func TestGoingEvidenceRawRequestAndReadLoginCannotReadDeniedIdentities(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "alice", "full", "")
	testserver.SeedMember(t, database, deps, "bob@example.com", "full", "")
	issue := apitest.CreateInteractionIssue(t, handler, "RAW", "raw identity marker", "source")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "raw comment"}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "raw message"}, "alice")
	question, err := api.ServerRecordGoingRequestForTest(served, store.WithSystemWork(t.Context()), model.BrowserActor("bob@example.com").Recorded(), "", "retained")
	if err != nil {
		t.Fatal(err)
	}
	if err := api.ServerRecordGoingSourcesForTest(served, store.WithSystemWork(t.Context()), question.ID,
		[]going.Hit{{Kind: "issue", ID: issue.Key}, {Kind: "comment", ID: comment.ID}, {Kind: "message", ID: message.ID}},
		nil, nil); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, database, "retained post arms", `insert into going_request_posts (request_id, comment_id, message_id)
		values ($1, $2, null), ($1, null, $3)`, question.ID, comment.ID, message.ID)
	if _, err := api.AppendGoingEventForTest(t.Context(), database.Pool, question.ID, going.Item(going.Hit{Kind: "issue", ID: issue.Key})); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	count := func(ctx context.Context, q store.Queryer, who string, want bool) {
		t.Helper()
		for _, table := range []string{"going_request_sources", "going_request_posts", "going_events"} {
			statement := `select count(*) from ` + table + ` where request_id=$1`
			var held, read int
			if err := database.Pool.QueryRow(t.Context(), statement, question.ID).Scan(&held); err != nil || held == 0 {
				t.Fatalf("%s holds %d rows of the answer (%v), want some", table, held, err)
			}
			if err := q.QueryRow(ctx, statement, question.ID).Scan(&read); err != nil || want && read != held || !want && read != 0 {
				t.Fatalf("%s reads %d of the %d rows of %s (%v), want every row=%t", who, read, held, table, err, want)
			}
		}
	}
	ctx, _ := goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob@example.com"))
	count(ctx, requests.Pool, "a request before the project is private", true)
	apitest.SeedExec(t, database, "hide raw identities", `update projects set visibility='private', owner='alice' where key='RAW'`)
	ctx, _ = goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob@example.com"))
	count(ctx, requests.Pool, "a request", false)
	for _, member := range []struct {
		name, roles string
		reads       bool
	}{
		{"a limited reader", store.LimitedReaderRole, false},
		{"a dump login that is a limited reader too", store.LimitedReaderRole + `, dispatch_dump_reader`, true},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context()))
		login := "going_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		for _, sql := range []string{
			`do $$ begin
				if to_regrole('dispatch_dump_reader') is null then create role dispatch_dump_reader nologin; end if; end $$`,
			`create role ` + login + ` nologin nosuperuser nobypassrls`,
			`grant ` + member.roles + ` to ` + login,
			`grant usage on schema public to ` + login,
			`grant select on going_request_sources, going_request_posts, going_events to ` + login,
			`grant ` + login + ` to current_user with set true, inherit false`,
			`set local role ` + login,
		} {
			if _, err := tx.Exec(t.Context(), sql); err != nil {
				_ = tx.Rollback(context.WithoutCancel(t.Context()))
				t.Fatal(err)
			}
		}
		count(t.Context(), tx, member.name, member.reads)
		var executable bool
		if err := tx.QueryRow(t.Context(), `select has_function_privilege(current_user,
			'public.going_request_sources_row_security_stamp()', 'EXECUTE')`).Scan(&executable); err != nil || executable {
			t.Fatalf("read login can execute evidence stamper=%t (%v)", executable, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var identities []byte
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_agg(jsonb_build_object('kind', kind, 'id', item_id))
		from going_request_sources where request_id=$1`, question.ID).Scan(&identities); err != nil || !json.Valid(identities) {
		t.Fatalf("retained owner evidence=%s (%v)", identities, err)
	}
}
