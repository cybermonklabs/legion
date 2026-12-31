//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

//nolint:paralleltest // It installs the process-wide block schema during requests.
func TestCompleteReadSurfacesReadAgainAfterEveryInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &apitest.CommentSchemaInstalls{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: installs, Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "SRFACE", "A complete response", "Spec.\n")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, apitest.SchemaCommentBody, map[string]string{"label": "Ship", "description": apitest.SchemaCommentBody})
	comment := apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": apitest.SchemaCommentBody})
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": apitest.SchemaCommentBody, "reply_to": comment.ID})
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "schema.md", apitest.SchemaCommentBody)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", apitest.SchemaCommentBody+"\n:::plan_task{#task steps=\"implementer\"}\nDo it.\n:::\n")
	apitest.EditToVersion(t, handler, plan.ID, 2, map[string]any{"op": "replace", "find": "Do it.", "with": "Do it twice."})
	api.ServerDetachedForTest(served).Wait()
	var sequence int64
	var versions int
	readWrites := func() (int64, int) {
		t.Helper()
		var seq int64
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select last_seq, (select count(*) from artifact_versions) from issues where key = $1`, issue.Key).Scan(&seq, &count); err != nil {
			t.Fatal(err)
		}
		return seq, count
	}
	sequence, versions = readWrites()
	for _, row := range []struct {
		name, path, match, tree string
	}{
		{"single ask", "/api/v1/asks/" + ask.ID, "\n\t\tfrom ask_followers f\n", "ask.question_tree"},
		{"single v2 ask", "/api/v2/asks/" + ask.ID + "?include=thread", "order by a.id", "question_tree"},
		{"v2 ask list", "/api/v2/asks?project=SRFACE&include=thread", "select statement_timestamp()", "items.0.question_tree"},
		{"v2 asks by activity", "/api/v2/issues/" + issue.Key + "/ask-threads?include=thread", "order by page.last_activity_at desc, page.id desc", "items.0.question_tree"},
		{"comment thread", "/api/v1/comments/" + comment.ID, "from comments where id = $1", "comment.body_tree"},
		{"comment v2 thread", "/api/v2/comments/" + comment.ID, "from comments where id = $1", "body_tree"},
		{"legacy inbox", "/api/v1/inbox?project=SRFACE", "with recursive ask_visibility as materialized", "0.question_tree"},
		{"issue detail", "/api/v1/issues/" + issue.Key, "select url, kind from issue_external_links where issue_key", "open_asks.0.question_tree"},
		{"live artifact text", "/api/v1/artifacts/" + document.ID + "/text", "select coalesce(d.delete_count, 0)", "markdown_tree"},
		{"stored artifact blocks", "/api/v1/artifacts/" + plan.ID + "/versions/2?blocks=true&task-identities=true", "select f.task_run_starts", "markdown_tree"},
	} {
		t.Run(row.name, func(t *testing.T) {
			installs.Match, installs.Install = row.match, nil
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			before := testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true})
			if before.Code != http.StatusOK {
				t.Fatalf("before the install: %d %s", before.Code, before.Body.Bytes())
			}
			old, held := apitest.ValueAt(t, before, row.tree)
			if !held || bytes.Contains(old, []byte(`"kind":"note"`)) {
				t.Fatalf("before the install: %s=%s, want the old tree", row.tree, old)
			}
			reads := 0
			installs.Install = func() {
				reads++
				if reads == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Error(err)
					}
				}
			}
			after := testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true, Counted: true})
			if after.Code != http.StatusOK {
				t.Fatalf("one install: reads=%d status=%d body=%s", reads, after.Code, after.Body.Bytes())
			}
			tree, held := apitest.ValueAt(t, after, row.tree)
			if reads != 2 || !held || !bytes.Contains(tree, []byte(`"kind":"note"`)) {
				t.Fatalf("one install: reads=%d %s=%s, want two whole reads and the installed tree", reads, row.tree, tree)
			}
			reads = 0
			installs.Install = func() {
				reads++
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					t.Error(err)
				}
			}
			unchanged := testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true, Counted: true})
			if unchanged.Code != http.StatusOK {
				t.Fatalf("unchanged: reads=%d status=%d body=%s, want 200", reads, unchanged.Code, unchanged.Body.Bytes())
			}
			if next, held := apitest.ValueAt(t, unchanged, row.tree); reads != 1 || !held || !bytes.Equal(next, tree) {
				t.Fatalf("unchanged: reads=%d tree=%s, want one read and the accepted tree", reads, next)
			}
			reads = 0
			installs.Install = func() {
				reads++
				if reads > 2 {
					return
				}
				since := pmdoc.BuiltSchemaVersion() + 1
				if reads == 2 {
					since = 1
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
					t.Error(err)
				}
			}
			twice := testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true, Counted: true})
			if twice.Code != http.StatusOK {
				t.Fatalf("two installs: reads=%d status=%d body=%s, want 200", reads, twice.Code, twice.Body.Bytes())
			}
			if last, held := apitest.ValueAt(t, twice, row.tree); reads != 3 || !held || !bytes.Equal(last, tree) {
				t.Fatalf("two installs: reads=%d %s=%s, want three whole reads and the tree of the last installed schema", reads, row.tree, last)
			}
			installs.Install = nil
			if seq, count := readWrites(); seq != sequence || count != versions {
				t.Fatalf("reads changed stored writes: sequence=%d versions=%d, want %d and %d", seq, count, sequence, versions)
			}
			api.ServerDetachedForTest(served).Wait()
		})
	}
	wrong := testserver.ListRead(t, handler, "/api/v2/asks/not-a-uuid", apitest.ListReadOptions{Trees: true})
	if wrong.Code != http.StatusNotFound || bytes.Contains(wrong.Body.Bytes(), []byte(`"question_tree"`)) {
		t.Fatalf("wrong ask id: %d %s, want not found without a tree", wrong.Code, wrong.Body.Bytes())
	}
}

//nolint:paralleltest // It installs the process-wide block schema during stream reads.
func TestTerminalAnswerStreamUsesTheSchemaInstalledBeforeItsEnding(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &apitest.CommentSchemaInstalls{Match: "from going_events\n\twhere request_id = $1::uuid and sequence > $2"}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: installs, Clock: clocktest.Held()})
	rig := testserver.GoingRoutesRig{Handler: handler, Database: database, Server: served}
	id := rig.RecordAnswer(t, going.Text(apitest.SchemaCommentBody), going.End(3, 0))
	stored := rig.StoredFrames(t, id)
	reads := 0
	installs.Install = func() {
		reads++
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			t.Error(err)
		}
	}
	response := testserver.ListRead(t, handler, "/api/v2/going-requests/"+id+"/stream", apitest.ListReadOptions{Trees: true, Counted: true})
	if response.Code != http.StatusOK || reads != 1 || response.Header().Get("Content-Type") != "text/event-stream" || !bytes.Contains(response.Body.Bytes(), []byte(`"kind":"note"`)) {
		t.Fatalf("ending after install: reads=%d status=%d body=%s, want the installed tree on the SSE ending", reads, response.Code, response.Body.Bytes())
	}
	installs.Install = nil
	if got := rig.StoredFrames(t, id); !reflect.DeepEqual(got, stored) {
		t.Fatalf("the stream rewrote frames: %+v, want %+v", got, stored)
	}
}

//nolint:paralleltest // It installs the process-wide block schema during complete response preparation.
func TestTerminalAnswerTreeIsMadeAgainWithItsCompleteResponse(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, moves := range []int{1, 2} {
		name := "one install"
		if moves == 2 {
			name = "two installs"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			answer, _, err := texttrees.PrepareDisplayResponse(t.Context(), func(ctx context.Context, _ pmdoc.Schema) ([]model.GraphFrame, error) {
				attempts++
				if attempts <= moves {
					since := 1
					if attempts == 2 {
						since = pmdoc.BuiltSchemaVersion() + 1
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
						t.Fatal(err)
					}
				}
				return core.FramesWithAnswerTreeForTest(ctx, []model.GraphFrame{{Sequence: 1, Name: "text", Data: map[string]json.RawMessage{"text": apitest.MarshalRead(t, apitest.SchemaCommentBody)}}, {Sequence: 2, Name: "end", Data: map[string]json.RawMessage{"words": json.RawMessage("3"), "items": json.RawMessage("0")}}}), nil
			})
			if attempts != moves+1 || err != nil || len(answer) != 2 {
				t.Fatalf("attempts=%d frames=%+v error=%v, want both frames from attempt %d", attempts, answer, err, moves+1)
			}
			if ending := apitest.MarshalRead(t, answer[1]); bytes.Contains(ending, []byte(`"kind":"note"`)) != (moves == 1) {
				t.Fatalf("%s: ending=%s, want the tree of the last installed schema", name, ending)
			}
		})
	}
}

//nolint:paralleltest // It clears display trees and installs the process-wide schema during response preparation.
func TestWrittenAskPreparationRetriesWithoutMutatingOrReplayingItsSource(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &apitest.CommentSchemaInstalls{Match: "with requested as materialized ("}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: installs, Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "WRTSCH", "A prepared write response", "Spec.\n")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, apitest.SchemaCommentBody, map[string]string{"label": "Ship", "description": apitest.SchemaCommentBody})
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": apitest.SchemaCommentBody,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: %d %s", answered.Code, answered.Body.Bytes())
	}
	routes := api.ServerAskRoutesForTest(served)
	read := func(ctx context.Context) *http.Request {
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v2/asks/"+ask.ID, nil)
		request.Header.Set(texttrees.Header, "1")
		return request
	}
	written := routes.NewWritten(read(t.Context()))
	if err := written.ReadBack(t.Context(), routes.Asks.Reads, ask.ID); err != nil {
		t.Fatal(err)
	}
	first, err := written.Row(read(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	source := apitest.MarshalRead(t, first)
	var sequence int64
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, issue.Key).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	api.ServerDetachedForTest(served).Wait()
	for _, moves := range []int{1, 2} {
		name := "one install"
		if moves == 2 {
			name = "two installs"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			pmdoc.ForgetDisplayTreesForTest()
			reads := 0
			installs.Install = func() {
				reads++
				if reads <= moves {
					since := 1
					if reads == 2 {
						since = pmdoc.BuiltSchemaVersion() + 1
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
						t.Error(err)
					}
				}
			}
			ctx := context.WithValue(t.Context(), apitest.CountedRead{}, true)
			answer, err := written.Row(read(ctx))
			if reads != moves+1 {
				t.Fatalf("tree reads=%d error=%v, want one response attempt more than installs", reads, err)
			}
			if moves == 2 {
				if err != nil || !bytes.Equal(source, apitest.MarshalRead(t, answer)) {
					t.Fatalf("two installs: answer=%s error=%v, want the answer of the last installed schema, %s", apitest.MarshalRead(t, answer), err, source)
				}
			} else if err != nil || answer.Answer == nil || len(answer.Options) != 1 ||
				!bytes.Contains(answer.QuestionTree, []byte(`"kind":"note"`)) ||
				!bytes.Contains(answer.Options[0].DescriptionTree, []byte(`"kind":"note"`)) ||
				!bytes.Contains(answer.Answer.TextTree, []byte(`"kind":"note"`)) {
				t.Fatalf("one install: answer=%s error=%v, want all texts under the installed schema", apitest.MarshalRead(t, answer), err)
			}
			installs.Install = nil
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			pmdoc.ForgetDisplayTreesForTest()
			if again, err := written.Row(read(t.Context())); err != nil || !bytes.Equal(source, apitest.MarshalRead(t, again)) {
				t.Fatalf("the written ask under its first schema again: %s error=%v, want %s: a repeat changed the rows it was drawn from", apitest.MarshalRead(t, again), err, source)
			}
			api.ServerDetachedForTest(served).Wait()
			var after int64
			if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, issue.Key).Scan(&after); err != nil || after != sequence {
				t.Fatalf("response preparation replayed a write: sequence=%d error=%v, want %d", after, err, sequence)
			}
		})
	}
}
