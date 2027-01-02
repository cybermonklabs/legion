//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func noticeEditFingerprint(t *testing.T, rig *testserver.NoticeReceiverRig, id string) string {
	t.Helper()
	var state string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select md5(concat(
		(select to_jsonb(c)::text from comments c where id=$1),
		(select to_jsonb(s)::text from comment_block_state s where comment_id=$1),
		(select md5(string_agg(b.xmin::text || ':' || b.ctid::text, ',' order by block_id)) from comment_blocks b where comment_id=$1),
		(select count(*) from post_body_history where comment_id=$1), ':',
		(select count(*) from events), ':',
		(select count(*) from comment_mentions), ':',
		(select count(*) from comment_deliveries), ':',
		(select count(*) from item_person_mentions), ':',
		(select count(*) from user_threads)))`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func requireNoticeEditSource(t *testing.T, rig *testserver.NoticeReceiverRig, id, want string) {
	t.Helper()
	var stored string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select body from comments where id=$1`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != want {
		t.Fatalf("stored correction has %d bytes, want the exact %d submitted bytes", len(stored), len(want))
	}
	for _, query := range []string{
		`select count(*) from comment_mentions where comment_id=$1`,
		`select count(*) from comment_deliveries where comment_id=$1`,
		`select count(*) from item_person_mentions where comment_id=$1`,
		`select count(*) from user_threads where thread_id=$1 and login='bob@example.com'`,
	} {
		if got := apitest.CountRows(t, rig.Database, query, id); got != 0 {
			t.Fatalf("edited notice acquired %d audience rows: %s", got, query)
		}
	}
}

func TestAnEnlargedNoticeIsShortenedOrDeletedByItsAuthor(t *testing.T) {
	t.Parallel()
	const daemon = "notice-daemon-no-status"
	const marker = "\n\n<!-- legion-outbox:7 -->"
	const sentence = "Dispatch refused the full list that this comment links, with status 403 and code PROJECT_SCOPE."
	const mentions = "Ready for [@Bob](dispatch://person/bob@example.com) and dispatch://role/a."
	const shortened = `Ready for [@Bob](dispatch\://person/bob@example.com) and dispatch\://role/a.` + marker
	newRig := func(t *testing.T) *testserver.NoticeReceiverRig {
		t.Helper()
		rig := testserver.NewNoticeReceiverRig(t)
		apitest.SeedPeople(t, rig.Database, apitest.MentionBob)
		apitest.SeedExec(t, rig.Database, "make the notice project private", `update projects set owner='alice',visibility='private' where key='TEST'`)
		apitest.SeedExec(t, rig.Database, "give the fixture person read access", `insert into project_access (project_key,principal_kind,principal,added_by)
		values ('TEST','person',$1,'{"kind":"user","id":"alice"}')`, apitest.MentionBob)
		delivering := rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/comments", map[string]any{"body": mentions})
		apitest.WantStatus(t, "answer", delivering, http.StatusCreated)
		deliveringID := apitest.DecodeBody[model.Comment](t, delivering).ID
		for _, query := range []string{
			`select count(*) from comment_mentions where comment_id=$1`,
			`select count(*) from item_person_mentions where comment_id=$1`,
			`select count(*) from user_threads where thread_id=$1 and login='bob@example.com'`,
		} {
			if apitest.CountRows(t, rig.Database, query, deliveringID) == 0 {
				t.Fatalf("the unescaped text reaches nobody, so the escaped one proves nothing: %s", query)
			}
		}
		apitest.SeedExec(t, rig.Database, "close the private issue", `update issues set status='done',closed_at=now() where key=$1`, rig.Issue)
		return rig
	}

	routes := []struct{ name, method, version, tail string }{
		{"PATCH v1", http.MethodPatch, "v1", ""},
		{"PATCH v2", http.MethodPatch, "v2", ""},
		{"PUT body", http.MethodPut, "v2", "/body"},
	}
	for _, kind := range []struct {
		name, raw, stored string
		refusal           any
		blocks, units     int
		editedOnce        bool
	}{
		{name: "units", raw: strings.Repeat("dispatch://role/a ", 1760) + marker, stored: strings.Repeat(`dispatch\://role/a `, 1760) + marker, blocks: 2, units: 33440},
		{name: "blocks", raw: strings.Repeat("x\n\n", 32767) + strings.TrimPrefix(marker, "\n\n"), stored: strings.Repeat("x\n\n", 32767) + sentence + marker,
			refusal: map[string]any{"status": 403, "code": "PROJECT_SCOPE"}, blocks: 32769, units: len(sentence), editedOnce: true},
	} {
		units := 0
		blocks := itemblocks.Split(kind.stored)
		for _, block := range blocks {
			units = max(units, text.Units16(block.Text))
		}
		if len(blocks) != kind.blocks || units != kind.units {
			t.Fatalf("%s: the stored notice has %d blocks, the largest of %d units, want %d and %d", kind.name, len(blocks), units, kind.blocks, kind.units)
		}
		post := func(t *testing.T, rig *testserver.NoticeReceiverRig) string {
			t.Helper()
			input := rig.Input(kind.raw)
			if kind.refusal != nil {
				input["artifact_refusal"] = kind.refusal
			}
			created := rig.Send(daemon, "", input)
			apitest.WantStatus(t, "answer", created, http.StatusCreated)
			comment := apitest.DecodeBody[model.Comment](t, created)
			if comment.Body != kind.stored {
				t.Fatalf("the notice is stored with %d bytes, want the %d expected ones", len(comment.Body), len(kind.stored))
			}
			return comment.ID
		}
		edited := routes
		if kind.editedOnce {
			edited = routes[:1]
		}
		for _, route := range edited {
			t.Run(kind.name+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				rig := newRig(t)
				id := post(t, rig)
				path := "/api/" + route.version + "/comments/" + id + route.tail
				tag := ""
				if route.method == http.MethodPut {
					read := rig.Serve(rig.Caller.Presenting(t, http.MethodGet, path, daemon, nil))
					apitest.WantStatus(t, "answer", read, http.StatusOK)
					tag = read.Header().Get("ETag")
				}
				edit := func(request *http.Request) *httptest.ResponseRecorder {
					if tag != "" {
						request.Header.Set("If-Match", tag)
					}
					return rig.Serve(request)
				}
				over := func(body map[string]any) map[string]any {
					if route.method == http.MethodPatch {
						body["words_revision"] = nil
					}
					return body
				}
				type refusedEdit struct {
					name    string
					request *http.Request
					status  int
					code    string
				}
				person := apitest.WithPerson(apitest.BrokerRequest(t, route.method, path, over(map[string]any{"body": shortened}), "", ""), apitest.BrokerTestPerson)
				refusals := []refusedEdit{
					{"the unchanged text", rig.Caller.Presenting(t, route.method, path, daemon, over(rig.Input(kind.stored))), http.StatusBadRequest, "CAP_EXCEEDED"},
					{"another session", rig.Caller.Presenting(t, route.method, path, "notice-session", over(map[string]any{"body": shortened})), http.StatusForbidden, "NOT_AUTHOR"},
					{"a person", person, http.StatusForbidden, "NOT_AUTHOR"},
					{"another project's daemon", rig.Caller.Presenting(t, route.method, path, "notice-other-daemon",
						over(map[string]any{"body": shortened, "actor": model.Actor{Kind: "session", ID: "legion-daemon:OTHER"}})), http.StatusForbidden, "PROJECT_SCOPE"},
				}
				if kind.editedOnce {
					refusals = nil
				}
				before := noticeEditFingerprint(t, rig, id)
				for _, refused := range refusals {
					answer := edit(refused.request)
					if answer.Code != refused.status || apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code != refused.code {
						t.Fatalf("%s: answer = %d %.300s, want %d %s", refused.name, answer.Code, answer.Body.String(), refused.status, refused.code)
					}
					if after := noticeEditFingerprint(t, rig, id); after != before {
						t.Fatalf("%s: the refused edit changed the comment, its blocks, its history, an event or an audience", refused.name)
					}
				}
				apitest.WantStatus(t, "answer", edit(rig.Caller.Presenting(t, route.method, path, daemon, over(rig.Input(shortened)))), http.StatusOK)
				requireNoticeEditSource(t, rig, id, shortened)
			})
		}
		t.Run(kind.name+"/DELETE", func(t *testing.T) {
			t.Parallel()
			rig := newRig(t)
			path := "/api/v2/comments/" + post(t, rig)
			apitest.WantStatus(t, "answer", rig.Serve(rig.Caller.Presenting(t, http.MethodDelete, path, daemon, nil)), http.StatusOK)
			read := rig.Serve(rig.Caller.Presenting(t, http.MethodGet, path, daemon, nil))
			apitest.WantStatus(t, "answer", read, http.StatusOK)
			if stored := apitest.DecodeBody[model.Comment](t, read); stored.DeletedAt == nil || stored.Body != "" {
				t.Fatalf("the deleted notice reads back with %d bytes, deleted at %v", len(stored.Body), stored.DeletedAt)
			}
		})
	}
}
