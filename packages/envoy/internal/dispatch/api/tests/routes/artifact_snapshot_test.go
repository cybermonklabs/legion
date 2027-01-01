//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

const (
	secondPassage = "The second passage."
	unusedID      = "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e"
	sightQuestion = "with sight_visibility as"
)

func twoVersions(t *testing.T, handler http.Handler, issue string) string {
	t.Helper()
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "read.md", "# Plan\n\nThe first passage.\n")
	return apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "read.md", "# Plan\n\n"+secondPassage+"\n").Artifact.ID
}

type snapshotRead struct{ name, path, id, accept string }

func snapshotReads(document, picture, ask, block string) []snapshotRead {
	return []snapshotRead{
		{"a document", "/api/v2/artifacts/{id}", document, ""},
		{"its live text and blocks", "/api/v2/artifacts/{id}?include=text,blocks", document, ""},
		{"its text and blocks at a version", "/api/v2/artifacts/{id}?version=1&include=text,blocks", document, ""},
		{"its versions", "/api/v2/artifacts/{id}/versions", document, ""},
		{"a version", "/api/v2/artifacts/{id}/versions/1", document, ""},
		{"a version's Markdown, downloaded", "/api/v2/artifacts/{id}/versions/1?download=true", document, ""},
		{"a version of a picture", "/api/v2/artifacts/{id}/versions/1", picture, ""},
		{"its changes", "/api/v2/artifacts/{id}/changes?version_from=1&version_to=2", document, ""},
		{"its form", "/api/v2/artifacts/{id}/spec-form", document, ""},
		{"a block", "/api/v2/artifacts/{id}/blocks/" + block, document, ""},
		{"an ask's rewrite", "/api/v2/asks/{id}/rewrite", ask, ""},
		{"an ask's rewrite, streamed", "/api/v2/asks/{id}/rewrite", ask, apitest.EventStream},
	}
}

func sendAsSnapshotReader(t *testing.T, rig *testserver.PrivateProjectRig, path, accept, tag string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader)
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	if tag != "" {
		request.Header.Set("If-None-Match", tag)
	}
	return rig.Serve(request)
}

func TestADocumentReadsAccessAndRowsInOneSnapshot(t *testing.T) {
	t.Parallel()
	forms := []struct {
		name    string
		sent    func(id string) string
		alone   func(sql string) bool
		looksUp bool
	}{
		{"a whole id", func(id string) string { return id }, func(sql string) bool {
			return strings.Contains(sql, access.Marker+"VisibleProjectsSQL") || strings.Contains(sql, "select a.sees from ")
		}, false},
		{"a prefix", func(id string) string { return id[:8] }, func(sql string) bool {
			return strings.Contains(sql, "from asks item") || strings.Contains(sql, "where a.id >= ")
		}, true},
	}
	for reader, limited := range map[string]bool{"a reader of some projects": true, "a reader of every project": false} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			hook := &afterStatement{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Files: filestest.NewMemory()})
			apitest.SeedSnapshotReader(t, rig.Database)
			if limited {
				apitest.RequireTaken(t, "create a project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEALED", "name": "SEALED"}), http.StatusCreated)
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, "SEALED")
			}
			issue := rig.Issue(t, apitest.PrivateTestProject, "Read beside the change", nil)
			document, ask := twoVersions(t, rig.Handler, issue), rig.OpenAsk(t, issue)
			picture := apitest.UploadImage(t, rig.Handler, issue, "map.png", "pixels").Artifact.ID
			block := testserver.BlockIDsByText(t, rig.Handler, document)[secondPassage]
			testserver.AwaitBackgroundWrites(t, rig.Served)
			for _, read := range snapshotReads(document, picture, ask, block) {
				for _, named := range forms {
					t.Run(read.name+" by "+named.name, func(t *testing.T) {
						send := func(id, tag string) *httptest.ResponseRecorder {
							return sendAsSnapshotReader(t, rig, strings.ReplaceAll(read.path, "{id}", id), read.accept, tag)
						}
						take := func() {
							apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
						}
						defer apitest.SeedExec(t, rig.Database, "give the project back", `update projects set visibility = 'public' where key = $1`, apitest.PrivateTestProject)
						id, missing := named.sent(read.id), named.sent(unusedID)
						before := send(id, "")
						tag, tagged := before.Header().Get("ETag"), read.accept == ""
						if before.Code != http.StatusOK || (tag != "") != tagged {
							t.Fatalf("control: %d %q %s, want 200 with a tag %t", before.Code, tag, before.Body, tagged)
						}
						if same := send(id, tag); tagged && (same.Code != http.StatusNotModified || same.Body.Len() != 0) {
							t.Errorf("by its tag: %d %s, want 304", same.Code, same.Body)
						}
						changed := false
						hook.arm(func(data pgx.TraceQueryStartData) bool { return named.alone(data.SQL) }, func(context.Context) {
							take()
							changed = true
						})
						during := send(id, "")
						if changed != named.looksUp {
							t.Errorf("the request reads what its caller may open, or the id, in a round trip of its own: %t, want %t", changed, named.looksUp)
						}
						if !changed {
							if during.Code != http.StatusOK || during.Body.String() != before.Body.String() {
								t.Errorf("once more: %d %s, want %s", during.Code, during.Body, before.Body)
							}
							hook.arm(nil, nil)
							take()
							during = send(id, "")
						}
						for what, answer := range map[string]*httptest.ResponseRecorder{"beside the change": during, "after it": send(id, ""), "after it, by its tag": send(id, tag)} {
							requireRefusedAsMissing(t, read.name+" "+what, http.StatusNotFound, answer, send(missing, ""), id, missing)
						}
					})
				}
			}
		})
	}
}

type statementsOfRequest struct {
	mu  sync.Mutex
	all []string
}

type statementsOfRequestKey struct{}

type statementTracer struct{}

func (statementTracer) add(ctx context.Context, statements ...string) {
	if of, ok := ctx.Value(statementsOfRequestKey{}).(*statementsOfRequest); ok {
		of.mu.Lock()
		defer of.mu.Unlock()
		of.all = append(of.all, statements...)
	}
}

func (s statementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.add(ctx, data.SQL)
	return ctx
}

func (statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s statementTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		s.add(ctx, query.SQL)
	}
	return ctx
}

func (statementTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (statementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

var readsRows = regexp.MustCompile(`(?i)\b(from|join)\s+(artifacts|artifact_versions|asks|ask_rewrites|issues)\b`)

func TestADocumentReadAsksForItsCallerBeforeItReadsARow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: statementTracer{}, Files: filestest.NewMemory()})
	apitest.SeedSnapshotReader(t, rig.Database)
	issue := rig.Issue(t, apitest.PrivateTestProject, "Read after the question", nil)
	document, ask := twoVersions(t, rig.Handler, issue), rig.OpenAsk(t, issue)
	picture := apitest.UploadImage(t, rig.Handler, issue, "map.png", "pixels").Artifact.ID
	block := testserver.BlockIDsByText(t, rig.Handler, document)[secondPassage]
	testserver.AwaitBackgroundWrites(t, rig.Served)
	for _, read := range snapshotReads(document, picture, ask, block) {
		t.Run(read.name, func(t *testing.T) {
			request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, strings.ReplaceAll(read.path, "{id}", read.id), nil, "", ""), apitest.SnapshotReader)
			if read.accept != "" {
				request.Header.Set("Accept", read.accept)
			}
			sent := &statementsOfRequest{}
			apitest.RequireTaken(t, "read "+read.name, rig.Serve(request.WithContext(context.WithValue(request.Context(), statementsOfRequestKey{}, sent))), http.StatusOK)
			question := slices.IndexFunc(sent.all, func(sql string) bool { return strings.Contains(sql, sightQuestion) })
			rows := slices.IndexFunc(sent.all, func(sql string) bool { return !strings.Contains(sql, sightQuestion) && readsRows.MatchString(sql) })
			if question < 0 || rows < question {
				t.Errorf("the question is statement %d and the first row statement %d, want the question before it: %q", question, rows, sent.all)
			}
		})
	}
}

type filesBesideAChange struct {
	*filestest.Memory
	act func()
}

func (f *filesBesideAChange) Get(ctx context.Context, sha string) (*files.Object, error) {
	object, err := f.Memory.Get(ctx, sha)
	if act := f.act; act != nil {
		f.act = nil
		act()
	}
	return object, err
}

func TestWhatADocumentReadTakesAfterItsSnapshotIsAskedForAgain(t *testing.T) {
	t.Parallel()
	for name, limited := range map[string]bool{"a reader of some projects": true, "a reader of every project": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hook, stored := &apitest.AfterTheBatchOf{SQL: core.ArtifactByIDStatement}, &filesBesideAChange{Memory: filestest.NewMemory()}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Files: stored})
			apitest.SeedSnapshotReader(t, rig.Database)
			if limited {
				apitest.RequireTaken(t, "create a project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEALED", "name": "SEALED"}), http.StatusCreated)
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, "SEALED")
			}
			issue := rig.Issue(t, apitest.PrivateTestProject, "Read beside the change", nil)
			document := twoVersions(t, rig.Handler, issue)
			picture := apitest.UploadImage(t, rig.Handler, issue, "map.png", "pixels").Artifact.ID
			block := testserver.BlockIDsByText(t, rig.Handler, document)[secondPassage]
			testserver.AwaitBackgroundWrites(t, rig.Served)
			changed := false
			take := func() {
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
				changed = true
			}
			for _, read := range []struct {
				name, path, id string
				arm            func()
			}{
				{"a live block", "/api/v2/artifacts/{id}/blocks/" + block, document, func() {
					hook.Act = take
					hook.Armed.Store(true)
				}},
				{"a block that the document does not hold", "/api/v2/artifacts/{id}/blocks/no-such-block", document, func() {
					hook.Act = take
					hook.Armed.Store(true)
				}},
				{"a file of the file store", "/api/v2/artifacts/{id}/versions/1", picture, func() { stored.act = take }},
			} {
				t.Run(read.name, func(t *testing.T) {
					defer apitest.SeedExec(t, rig.Database, "give the project back", `update projects set visibility = 'public' where key = $1`, apitest.PrivateTestProject)
					send := func(id string) *httptest.ResponseRecorder {
						return sendAsSnapshotReader(t, rig, strings.ReplaceAll(read.path, "{id}", id), "", "")
					}
					want := http.StatusOK
					if strings.HasSuffix(read.path, "/no-such-block") {
						want = http.StatusNotFound
					}
					if before := send(read.id); before.Code != want || strings.Contains(before.Body.String(), "ARTIFACT_NOT_FOUND") {
						t.Fatalf("control: %d %s, want %d from the document", before.Code, before.Body, want)
					}
					changed = false
					read.arm()
					during := send(read.id)
					if !changed {
						t.Fatal("the read ran nothing that the change waits for")
					}
					requireRefusedAsMissing(t, read.name, http.StatusNotFound, during, send(unusedID), read.id, unusedID)
				})
			}
		})
	}
}

func TestAShortBlockIDOnAnUnseenDocumentAnswersForTheDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	document := twoVersions(t, rig.Handler, rig.Issue(t, apitest.PrivateTestProject, "Read by a short block id", nil))
	blocks := map[string]string{
		"a block of the document":   testserver.BlockIDsByText(t, rig.Handler, document)[secondPassage][:8],
		"a block that no one wrote": unusedID[:8],
	}
	codeOf := func(answer *httptest.ResponseRecorder) string {
		if answer.Code == http.StatusOK {
			return ""
		}
		return apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code
	}
	read := func(id, block string) *httptest.ResponseRecorder {
		return sendAsSnapshotReader(t, rig, "/api/v2/artifacts/"+id+"/blocks/"+block, "", "")
	}
	for name, want := range map[string]string{"a block of the document": "", "a block that no one wrote": "BLOCK_NOT_FOUND"} {
		if answer := read(document, blocks[name]); codeOf(answer) != want {
			t.Errorf("control: %s, on a document that the caller sees: %d %s, want the code %q", name, answer.Code, answer.Body, want)
		}
		if answer := read(unusedID, blocks[name]); codeOf(answer) != "ARTIFACT_NOT_FOUND" {
			t.Errorf("%s, on a document that is not there: %d %s, want 404 ARTIFACT_NOT_FOUND", name, answer.Code, answer.Body)
		}
	}
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	for name, block := range blocks {
		answer := read(document, block)
		if codeOf(answer) != "ARTIFACT_NOT_FOUND" {
			t.Errorf("%s, on a document that the caller does not see: %d %s, want 404 ARTIFACT_NOT_FOUND", name, answer.Code, answer.Body)
		}
		requireRefusedAsMissing(t, name, http.StatusNotFound, answer, read(unusedID, block), document, unusedID)
	}
}
