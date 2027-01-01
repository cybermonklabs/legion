//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var oneAskReads = []string{"/api/v2/asks/{id}", "/api/v2/asks/{id}?include=thread", "/api/v2/asks/{id}?include=mark", "/api/v1/asks/{id}"}

func requireRefusedAsMissing(t *testing.T, what string, status int, answer, missing *httptest.ResponseRecorder, name, missingName string) {
	t.Helper()
	want := strings.ReplaceAll(missing.Body.String(), missingName, name)
	headers := apitest.SightSameHeaders(answer.Header(), apitest.SightCall{Sent: []string{name}}, missing.Header(), apitest.SightCall{Sent: []string{missingName}})
	if answer.Code != status || missing.Code != status || answer.Body.String() != want || !headers {
		t.Errorf("%s: %d %v %s, want %d and what a missing one answers: %d %v %s", what, answer.Code, answer.Header(), answer.Body, status, missing.Code, missing.Header(), want)
	}
}

func TestAnAskReadsAccessAndRowInOneSnapshot(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		name    string
		limited bool
	}{{"a reader of some projects", true}, {"a reader of every project", false}} {
		for _, named := range []struct {
			name, missing string
			sent          func(id string) string
			alone         func(sql string) bool
			looksUp       bool
		}{
			{"a whole id", "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e", func(id string) string { return id }, func(sql string) bool {
				return strings.Contains(sql, access.Marker+"VisibleProjectsSQL") || strings.Contains(sql, "select a.sees from ")
			}, false},
			{"a prefix", "5d4a3b2c", func(id string) string { return id[:8] }, func(sql string) bool { return strings.Contains(sql, "from asks item") }, true},
		} {
			for _, read := range oneAskReads {
				t.Run(reader.name+" by "+named.name+" "+read, func(t *testing.T) {
					t.Parallel()
					hook := &afterStatement{}
					rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
					apitest.SeedSnapshotReader(t, rig.Database)
					if reader.limited {
						apitest.RequireTaken(t, "create a project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEALED", "name": "SEALED"}), http.StatusCreated)
						apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, "SEALED")
					}
					issue := rig.Issue(t, apitest.PrivateTestProject, "Asked beside the change", nil)
					ask := rig.OpenAsk(t, issue)
					apitest.RequireTaken(t, "reply to the ask", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "One reply.", "ask_id": ask}), http.StatusCreated)
					testserver.AwaitBackgroundWrites(t, rig.Served)
					send := func(id, tag string) *httptest.ResponseRecorder {
						request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, strings.ReplaceAll(read, "{id}", id), nil, "", ""), apitest.SnapshotReader)
						if tag != "" {
							request.Header.Set("If-None-Match", tag)
						}
						return rig.Serve(request)
					}
					id := named.sent(ask)
					before := send(id, "")
					tag := before.Header().Get("ETag")
					if tagged := strings.HasPrefix(read, "/api/v2/"); before.Code != http.StatusOK || !strings.Contains(before.Body.String(), ask) || (tag != "") != tagged {
						t.Fatalf("control: %d %q %s, want 200 with the ask and a tag %t", before.Code, tag, before.Body, tagged)
					} else if same := send(id, tag); tagged && same.Code != http.StatusNotModified {
						t.Errorf("the ask by its tag: %d %s, want 304", same.Code, same.Body)
					}
					changed := false
					hook.arm(func(data pgx.TraceQueryStartData) bool { return named.alone(data.SQL) }, func(context.Context) {
						apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
						changed = true
					})
					during := send(id, "")
					if changed != named.looksUp {
						t.Errorf("the request reads what its caller may open, or the id, in a round trip of its own: %t, want %t", changed, named.looksUp)
					}
					if !changed {
						if during.Code != http.StatusOK || during.Body.String() != before.Body.String() {
							t.Errorf("the ask once more: %d %s, want %s", during.Code, during.Body, before.Body)
						}
						hook.arm(nil, nil)
						apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
						during = send(id, "")
					}
					for what, answer := range map[string]*httptest.ResponseRecorder{"beside the change": during, "after it": send(id, ""), "after it, by its tag": send(id, tag)} {
						requireRefusedAsMissing(t, "the ask "+what, http.StatusNotFound, answer, send(named.missing, ""), id, named.missing)
					}
				})
			}
		}
	}
}

func TestAnUnseenAskIsRefusedAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	ask := rig.OpenAsk(t, rig.Issue(t, apitest.PrivateTestProject, "Asked behind the door", nil))
	own := rig.OpenAsk(t, rig.Issue(t, apitest.BrokerTestProject, "Asked in the token's project", nil))
	reads := append(slices.Clone(oneAskReads), testserver.WithAsOf(t, "/api/v1/asks/{id}", apitest.DatabaseCut(t, rig.Database)))
	forms := map[string]func(string) string{"a whole id": func(id string) string { return id }, "a prefix": func(id string) string { return id[:8] }}
	person := func(path string) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
	}
	token := func(path string) *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	}
	const none = "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e"
	pathTo := func(read, id string) string {
		return strings.NewReplacer("{id}", id, "%7Bid%7D", id).Replace(read)
	}
	words := map[string]string{}
	for _, read := range reads {
		for _, sent := range forms {
			words[pathTo(read, sent(none))] = person(pathTo(read, sent(none))).Body.String()
		}
	}
	rig.MakePrivate(t)
	for name, send := range map[string]func(string) *httptest.ResponseRecorder{"a person": person, "a token of another project": token} {
		for _, read := range reads {
			for named, sent := range forms {
				t.Run(name+" by "+named+" "+read, func(t *testing.T) {
					path := func(id string) string { return pathTo(read, sent(id)) }
					hidden, missing, visible := send(path(ask)), send(path(none)), send(path(own))
					refused, answered := http.StatusNotFound, http.StatusOK
					if name != "a person" && strings.HasSuffix(read, "include=mark") {
						answered = http.StatusForbidden
						if named == "a whole id" {
							refused = http.StatusForbidden
						}
					}
					requireRefusedAsMissing(t, "an unseen ask", refused, hidden, missing, sent(ask), sent(none))
					if want := words[path(none)]; name == "a person" && missing.Body.String() != want {
						t.Errorf("a missing ask has other words for a reader of some projects: %s, want %s", missing.Body, want)
					}
					if visible.Code != answered || answered == http.StatusOK && !strings.Contains(visible.Body.String(), own) {
						t.Errorf("control: an ask that the caller may open: %d %s, want %d", visible.Code, visible.Body, answered)
					}
				})
			}
		}
	}
}

type afterBatch struct {
	afterStatement
	holds string
	act   func()
}

type afterBatchMark struct{}

func (a *afterBatch) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if a.act == nil || !slices.ContainsFunc(data.Batch.QueuedQueries, func(query *pgx.QueuedQuery) bool { return strings.Contains(query.SQL, a.holds) }) {
		return ctx
	}
	act := a.act
	a.act = nil
	return context.WithValue(ctx, afterBatchMark{}, act)
}

func (*afterBatch) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*afterBatch) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if act, ok := ctx.Value(afterBatchMark{}).(func()); ok {
		act()
	}
}

func TestAnAskAndItsRepliesAreOfOneSnapshot(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"/api/v2/asks/{id}?include=thread", "/api/v1/asks/{id}"} {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			hook := &afterBatch{holds: "a.id = $"}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			issue := rig.Issue(t, apitest.PrivateTestProject, "Asked and answered", nil)
			ask := rig.OpenAsk(t, issue)
			replied := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "One reply.", "ask_id": ask, "mentions": []map[string]string{{"target": "session:s1"}}})
			apitest.RequireTaken(t, "reply to the ask", replied, http.StatusCreated)
			reply := apitest.DecodeBody[model.Comment](t, replied)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			send := func() string {
				answer := rig.AsPerson(t, http.MethodGet, strings.ReplaceAll(read, "{id}", ask), nil)
				apitest.RequireTaken(t, "read the ask", answer, http.StatusOK)
				return answer.Body.String()
			}
			before, changed := send(), false
			hook.act = func() {
				apitest.SeedExec(t, rig.Database, "take the reply's mention", `delete from comment_mentions where comment_id = $1`, reply.ID)
				changed = true
			}
			during := send()
			if !changed || during != before {
				t.Errorf("a change after the first batch (%t) shows in the answer: %s, want %s", changed, during, before)
			}
			if after := send(); after == before {
				t.Errorf("control: the change shows in no later answer: %s", after)
			}
		})
	}
}

type heldBehindTheQuestion struct {
	afterStatement
	armed atomic.Bool
}

const (
	questionOfAnAsk   = "with sight_visibility as materialized"
	holdTheBatch      = `select pg_advisory_xact_lock(hashtext('between the question and the ask'))`
	waitBehindTheHold = `select pg_advisory_xact_lock_shared(hashtext('between the question and the ask'))`
)

func (h *heldBehindTheQuestion) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	question := slices.IndexFunc(data.Batch.QueuedQueries, func(query *pgx.QueuedQuery) bool { return strings.Contains(query.SQL, questionOfAnAsk) })
	if question >= 0 && h.armed.CompareAndSwap(true, false) {
		data.Batch.QueuedQueries = slices.Insert(data.Batch.QueuedQueries, question+1, &pgx.QueuedQuery{SQL: waitBehindTheHold})
	}
	return ctx
}

func (*heldBehindTheQuestion) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*heldBehindTheQuestion) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAChangeBetweenTheQuestionAndTheAskShowsInNeither(t *testing.T) {
	t.Parallel()
	for _, read := range oneAskReads {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			hook := &heldBehindTheQuestion{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			apitest.SeedSnapshotReader(t, rig.Database)
			ask := rig.OpenAsk(t, rig.Issue(t, apitest.PrivateTestProject, "Asked beside the change", nil))
			testserver.AwaitBackgroundWrites(t, rig.Served)
			path := strings.ReplaceAll(read, "{id}", ask)
			send := func() *httptest.ResponseRecorder {
				return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
			}
			before := send()
			apitest.RequireTaken(t, "read the ask", before, http.StatusOK)
			holder, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
			defer release()
			if _, err := holder.Exec(t.Context(), holdTheBatch); err != nil {
				t.Fatalf("hold the batch: %v", err)
			}
			hook.armed.Store(true)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- send() }()
			apitest.WaitForLockWait(t, rig.Database, "%between the question and the ask%", answered)
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
			const reworded = "Which way after the change?"
			apitest.SeedExec(t, rig.Database, "reword the ask", `update asks set question = $2 where id = $1::uuid`, ask, reworded)
			release()
			if during := apitest.AwaitResponse(t, answered); during.Code != http.StatusOK || during.Body.String() != before.Body.String() {
				t.Errorf("a change between the question and the ask: %d %s, want %s", during.Code, during.Body, before.Body)
			}
			if after := send(); after.Code != http.StatusNotFound {
				t.Errorf("control: after the change the reader gets %d %s, want 404", after.Code, after.Body)
			}
			if owner := rig.AsPerson(t, http.MethodGet, path, nil); owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), reworded) {
				t.Errorf("control: after the change the owner gets %d %s, want the new words", owner.Code, owner.Body)
			}
		})
	}
}
