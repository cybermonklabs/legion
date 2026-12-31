//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	createProofApprovedText = "# Rollout\n\nThe service ships behind a flag.\n"
	createProofTextRestored = "this version's text is that version's, unchanged."
	createProofBlockAnswers = "the server-owned attributes of its ask blocks, which hold no answer, were the whole change since it."
)

var createProofSession = map[string]any{"kind": "session", "id": apitest.TourRecipient}

type createProofDocument struct {
	id, slug, key, owner string
	version              int
}

func createProofUploaded(t *testing.T, tour *testserver.RouteTour, onProject bool) *createProofDocument {
	t.Helper()
	document := &createProofDocument{}
	at := "/api/v2/issues/"
	if onProject {
		document.key, at = tour.Project(t), "/api/v2/projects/"
	} else {
		document.key = tour.Issue(t).Key
	}
	uploaded := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, at+document.key+"/artifacts",
		map[string]any{"name": "rollout.md", "content": createProofApprovedText}, http.StatusCreated)).Artifact
	document.id, document.slug, document.owner = uploaded.ID, uploaded.Slug, "issue:"+document.key
	if onProject {
		document.owner = "artifact:" + document.id
	}
	return document
}

func (document *createProofDocument) Approve(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	testserver.AwaitSettled(t, tour.Database, document.id)
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+document.id+"/reviews",
		map[string]any{"state": "approved"}, http.StatusCreated)
	document.version = apitest.LatestVersion(t, tour.Database, document.id).Number
}

func (document *createProofDocument) change(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "a flag", "with": "a canary"}}}, http.StatusOK)
	testserver.AwaitSettled(t, tour.Database, document.id)
}

func (document *createProofDocument) Path() map[string]string {
	return map[string]string{"id": document.id, "key": document.key, "slug": document.slug}
}

func (document *createProofDocument) newest(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text, issue_key from artifacts where kind = 'doc' order by created_at desc limit 1`).
		Scan(&document.id, &document.key); err != nil {
		t.Fatal(err)
	}
	document.owner = "issue:" + document.key
}

func createProofCarriedEvent(document *createProofDocument, version int, reason string) createProofExpectedEvent {
	return createProofEventFields("artifact.approved", document.owner, map[string]any{
		"artifact_id": document.id, "version": version, "kind": "person", "carries_version": document.version,
		"reason": docs.CarriedReviewReasonPrefix + strconv.Itoa(document.version) + ": " + reason,
	})
}

func createProofCreatedID(created []createProofRow, table string) any {
	for _, row := range created {
		if row.Table == table {
			return row.Body["id"]
		}
	}
	return nil
}

func createProofBlockAskEvent(created []createProofRow, owner, document string) createProofExpectedEvent {
	return createProofEventFields("ask.opened", owner, map[string]any{
		"id": createProofCreatedID(created, "asks"), "block_artifact.id": document, "block_id": "tour-way",
		"question": "Which way does the block go?", "scope_artifact_id": document,
	})
}

type createProofTextWrite struct {
	route    string
	project  bool
	status   int
	kept     bool
	restores func(*testing.T, *testserver.RouteTour, *createProofDocument) map[string]any
	asks     map[string]any
}

func createProofTextWrites() []createProofTextWrite {
	body := func(body map[string]any) func(*testing.T, *testserver.RouteTour, *createProofDocument) map[string]any {
		return func(*testing.T, *testserver.RouteTour, *createProofDocument) map[string]any { return body }
	}
	upload := func(content string) map[string]any { return map[string]any{"name": "rollout.md", "content": content} }
	edit := func(op map[string]any) map[string]any { return map[string]any{"ops": []map[string]any{op}} }
	restoring, asking := edit(map[string]any{"op": "replace", "find": "a canary", "with": "a flag"}),
		edit(map[string]any{"op": "insert", "after": "end", "markdown": apitest.TourQuestionBlock})
	rebuilt := func(t *testing.T, tour *testserver.RouteTour, document *createProofDocument) map[string]any {
		t.Helper()
		if err := api.ServerDepsForTest(tour.Served).Docs.Evict(t.Context(), document.id); err != nil {
			t.Fatalf("close the document's room: %v", err)
		}
		apitest.SeedExec(t, tour.Database, "the document's owed settlement cleared", `delete from doc_settlements_pending where artifact_id = $1`, document.id)
		apitest.SeedExec(t, tour.Database, "a history that no build reads", `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document.id)
		return map[string]any{"markdown": createProofApprovedText}
	}
	var writes []createProofTextWrite
	for _, version := range []string{"/api/v1", "/api/v2"} {
		rebuild := "/artifacts/{id}/rebuilds"
		if version == "/api/v1" {
			rebuild = "/artifacts/{id}/rebuild"
		}
		writes = append(writes,
			createProofTextWrite{route: "POST " + version + "/issues/{key}/artifacts", status: http.StatusCreated,
				restores: body(upload(createProofApprovedText)), asks: upload("# Rollout\n\n" + apitest.TourQuestionBlock)},
			createProofTextWrite{route: "POST " + version + "/projects/{key}/artifacts", status: http.StatusCreated, project: true,
				restores: body(upload(createProofApprovedText)), asks: upload("# Rollout\n\n" + apitest.TourQuestionBlock)},
			createProofTextWrite{route: "POST " + version + "/artifacts/{id}/edits", status: http.StatusOK, restores: body(restoring), asks: asking},
			createProofTextWrite{route: "POST " + version + "/artifacts/{id}/versions", status: http.StatusCreated, kept: true, restores: body(map[string]any{"summary": "The approved text, named."})},
			createProofTextWrite{route: "POST " + version + rebuild, status: http.StatusOK, restores: rebuilt},
		)
	}
	for _, owner := range []string{"issues", "projects"} {
		at := "POST /api/v1/" + owner + "/{key}/artifacts/{slug}/"
		writes = append(writes,
			createProofTextWrite{route: at + "edits", status: http.StatusOK, project: owner == "projects", restores: body(restoring), asks: asking},
			createProofTextWrite{route: at + "versions", status: http.StatusCreated, project: owner == "projects", kept: true, restores: body(map[string]any{"summary": "The approved text, named."})},
		)
	}
	return writes
}

func documentCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, version := range []string{"/api/v1", "/api/v2"} {
		fixtures = append(fixtures, createProofFixture{
			Route: "POST " + version + "/projects/{key}/artifacts", Variant: "a-file", Status: http.StatusCreated,
			Stores: map[string]int{"artifacts": 1, "artifact_versions": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				return tour, testserver.TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: testserver.TourPerson("alice"), Body: apitest.TourUpload{
					Fields: map[string]string{"name": "rollout.txt"}, Filename: "rollout.txt", ContentType: "text/plain", Content: []byte("The rollout's log.\n"),
				}}
			},
		})
	}
	for _, write := range createProofTextWrites() {
		held := &createProofDocument{}
		fixtures = append(fixtures, createProofFixture{
			Route: write.route, Variant: "restores-the-approved-text", Status: write.status,
			Stores: map[string]int{"artifact_versions": 1, "artifact_reviews": 1, "doc_updates": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				*held = *createProofUploaded(t, tour, write.project)
				held.Approve(t, tour)
				if !write.kept {
					held.change(t, tour)
				}
				return tour, testserver.TourRequest{Path: held.Path(), Body: write.restores(t, tour, held), As: testserver.TourPerson("alice")}
			},
			ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
				number := apitest.LatestVersion(t, tour.Database, held.id).Number + 1
				summary, _ := request.Body.(map[string]any)["summary"].(string)
				fields := map[string]any{"artifact_id": held.id, "name": "rollout.md", "version.number": number, "version.named": write.kept}
				if summary != "" {
					fields["version.summary"] = summary
				}
				return createProofEventList(createProofCarriedEvent(held, number, createProofTextRestored), createProofEventFields("artifact.version", held.owner, fields))
			},
		})
		if write.kept {
			delete(fixtures[len(fixtures)-1].Stores, "doc_updates")
		}
		if strings.Contains(write.route, "/rebuild") {
			rebuilt := &createProofDocument{}
			fixtures = append(fixtures, createProofFixture{
				Route: write.route, Variant: "question-block", Status: write.status,
				Stores: map[string]int{"artifact_versions": 1, "doc_updates": 1, "asks": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					*rebuilt = *createProofUploaded(t, tour, write.project)
					testserver.AwaitSettled(t, tour.Database, rebuilt.id)
					body := write.restores(t, tour, rebuilt)
					body["markdown"] = "# Rollout\n\n" + apitest.TourQuestionBlock
					return tour, testserver.TourRequest{Path: rebuilt.Path(), Body: body, As: testserver.TourPerson("alice")}
				},
				ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) createProofEventBuilder {
					document := createProofCaptureDocument(t, tour, rebuilt.id, "", "")
					return func(_ *testing.T, _ *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
						return []createProofExpectedEvent{createProofVersionEvent(document, false, nil), createProofBlockAskEvent(rows, rebuilt.owner, rebuilt.id)}
					}
				},
			})
		}
		if write.asks == nil {
			continue
		}
		stores := map[string]int{"artifact_versions": 1, "doc_updates": 1, "asks": 1, "ask_followers": 1}
		created := strings.HasSuffix(write.route, "/artifacts")
		if created {
			stores["artifacts"] = 1
		}
		asked := &createProofDocument{}
		fixtures = append(fixtures, createProofFixture{
			Route: write.route, Variant: "question-block-by-a-session", Status: write.status, Stores: stores,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				body := maps.Clone(write.asks)
				body["actor"] = createProofSession
				request := testserver.TourRequest{Body: body, As: testserver.TourBearer("agent-token")}
				switch {
				case !created:
					*asked = *createProofUploaded(t, tour, write.project)
					testserver.AwaitSettled(t, tour.Database, asked.id)
					request.Path = asked.Path()
				case write.project:
					request.Path = map[string]string{"key": tour.Project(t)}
				default:
					asked.owner = "issue:" + tour.Issue(t).Key
					request.Path = map[string]string{"key": strings.TrimPrefix(asked.owner, "issue:")}
				}
				return tour, request
			},
			ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) createProofEventBuilder {
				if !created {
					asked.version = apitest.LatestVersion(t, tour.Database, asked.id).Number
				}
				return func(t *testing.T, first *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
					if !created {
						return []createProofExpectedEvent{createProofEventFields("artifact.version", asked.owner, map[string]any{
							"artifact_id": asked.id, "name": "rollout.md", "version.number": asked.version + 1, "version.named": false,
						}), createProofBlockAskEvent(rows, asked.owner, asked.id)}
					}
					id, owner := createProofAnswerID(t, createProofAnswer(t, first), "artifact.id"), asked.owner
					if write.project {
						owner = "artifact:" + id
					}
					return []createProofExpectedEvent{createProofEventFields("artifact.created", owner, map[string]any{
						"artifact.id": id, "artifact.name": "rollout.md", "artifact.versions.0.number": 1,
					}), createProofBlockAskEvent(rows, owner, id)}
				}
			},
		})
	}
	return slices.Concat(fixtures, acceptCreateProofFixtures(), sessionCreateProofFixtures())
}

func approvedCreateProofFixtures(fixtures []createProofFixture) []createProofFixture {
	closing := map[string]createProofFixture{}
	for _, fixture := range fixtures {
		if fixture.Variant == "closed-with-question-block" {
			closing[fixture.Route] = fixture
		}
	}
	var approved []createProofFixture
	for _, base := range fixtures {
		switch base.Variant {
		case "question-block-answered", "question-block-declined", "question-block-resolved", "question-block-retracted":
			approved = append(approved, createProofCarrying(base, createProofBlockAnswers, func(t *testing.T, tour *testserver.RouteTour, held *createProofDocument) testserver.TourRequest {
				_, request := base.Setup(t, tour)
				held.newest(t, tour)
				held.Approve(t, tour)
				return request
			}))
		case "block-backed-reword-new-document-version":
			approved = append(approved, createProofCarrying(base, createProofTextRestored, func(t *testing.T, tour *testserver.RouteTour, held *createProofDocument) testserver.TourRequest {
				_, request := base.Setup(t, tour)
				held.newest(t, tour)
				held.Approve(t, tour)
				apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/asks/"+request.Path["id"], map[string]any{"question": "Which way, then?"}, http.StatusOK)
				testserver.AwaitSettled(t, tour.Database, held.id)
				request.Body = map[string]any{"question": "Which way does the block go?"}
				return request
			}))
		case "reopened-with-question-block":
			approved = append(approved, createProofCarrying(base, createProofTextRestored, func(t *testing.T, tour *testserver.RouteTour, held *createProofDocument) testserver.TourRequest {
				_, request := closing[base.Route].Setup(t, tour)
				held.newest(t, tour)
				held.Approve(t, tour)
				apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+held.key, map[string]any{"status": "done"}, http.StatusOK)
				testserver.AwaitSettled(t, tour.Database, held.id)
				body, _ := createProofStatusBody(base.Route, "todo")
				if _, marked := request.Body.(map[string]any)["write_id"]; marked {
					body["expected_sequence"], body["write_id"] = apitest.IssueLastSeq(t, tour.Database, held.key), uuid.NewString()
				}
				request.Body = body
				return request
			}))
		case "anchored-insert-rejected", "pending-browser-insert-suggestion-new-document-version":
			approved = append(approved, createProofCarrying(base, createProofTextRestored, func(t *testing.T, tour *testserver.RouteTour, held *createProofDocument) testserver.TourRequest {
				_, request := base.Setup(t, tour)
				*held = *createProofUploaded(t, tour, false)
				held.Approve(t, tour)
				request.Path = map[string]string{"id": held.insertion(t, tour)}
				return request
			}))
		}
	}
	return approved
}

func createProofCarrying(base createProofFixture, reason string, setup func(*testing.T, *testserver.RouteTour, *createProofDocument) testserver.TourRequest) createProofFixture {
	createProofEventContract(&base)
	carrying, held := base, &createProofDocument{}
	carrying.Variant += "-carries-the-approval"
	carrying.Stores = maps.Clone(base.Stores)
	carrying.Stores["artifact_reviews"] = 1
	carrying.Setup = func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
		return tour, setup(t, tour, held)
	}
	carrying.ExpectEvents = func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
		build, number := base.ExpectEvents(t, tour, request), apitest.LatestVersion(t, tour.Database, held.id).Number+1
		return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
			expected := build(t, first, created)
			at := slices.IndexFunc(expected, func(event createProofExpectedEvent) bool {
				return event.Type == "artifact.version" || event.Type == "comment.deleted"
			})
			return slices.Insert(expected, at, createProofCarriedEvent(held, number, reason))
		}
	}
	return carrying
}

func (document *createProofDocument) insertion(t *testing.T, tour *testserver.RouteTour) string {
	t.Helper()
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "a flag", "with": "a flag and a canary"}}}, http.StatusOK)
	testserver.AwaitSettled(t, tour.Database, document.id)
	service, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(tour.Served).Docs)
	if !ok {
		t.Fatalf("browser suggestion setup needs a document service, got %T", api.ServerDepsForTest(tour.Served).Docs)
	}
	apitest.WriteBrowserMark(t, tour.Database, service, document.id, docs.MarkSpec{
		Kind: docs.MarkSuggestion, ID: "m-inserted", Attrs: apitest.BrowserSuggestionAttrs("m-inserted", "user:alice", "insert"),
	}, " and a canary")
	comment := apitest.CreateThreadComment(t, tour.Handler, document.key, map[string]any{
		"body": "Take this insertion?", "anchor": map[string]any{"artifact": document.slug, "mark_id": "m-inserted"},
		"suggestion": map[string]string{"replace_with": ""},
	}, "alice")
	testserver.AwaitSettled(t, tour.Database, document.id)
	return comment.ID
}

func acceptCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range []string{"POST /api/v1/comments/{id}/accept", "PUT /api/v2/comments/{id}/state"} {
		arm, body := "", map[string]any{}
		if strings.HasPrefix(route, "PUT ") {
			arm, body = "accepted", map[string]any{"state": "accepted"}
		}
		for _, suggestion := range []struct {
			variant, quote, with string
			restores, bySession  bool
			stores               map[string]int
		}{
			{"restores-the-approved-text", "a canary", "a flag", true, false, map[string]int{"artifact_versions": 1, "artifact_reviews": 1, "doc_updates": 2}},
			{"question-block", "The service ships behind a flag.", apitest.TourQuestionBlock, false, false, map[string]int{"artifact_versions": 1, "asks": 1, "doc_updates": 2}},
			{"question-block-by-a-session", "The service ships behind a flag.", apitest.TourQuestionBlock, false, true, map[string]int{"artifact_versions": 1, "asks": 1, "ask_followers": 1, "doc_updates": 2}},
		} {
			held := &createProofDocument{}
			var block *string
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: suggestion.variant, Arm: arm, Status: http.StatusOK, Stores: suggestion.stores,
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					*held = *createProofUploaded(t, tour, false)
					if suggestion.restores {
						held.Approve(t, tour)
						held.change(t, tour)
					}
					comment := apitest.CreateThreadComment(t, tour.Handler, held.key, map[string]any{
						"body": "Say it as it was.", "anchor": map[string]any{"artifact": held.slug, "quote": suggestion.quote},
						"suggestion": map[string]any{"replace_with": suggestion.with},
					}, "alice")
					block = comment.Anchor.BlockID
					testserver.AwaitSettled(t, tour.Database, held.id)
					request := testserver.TourRequest{Path: map[string]string{"id": comment.ID}, Body: maps.Clone(body), As: testserver.TourPerson("alice")}
					if suggestion.bySession {
						request.Body.(map[string]any)["actor"], request.As = createProofSession, testserver.TourBearer("agent-token")
					}
					return tour, request
				},
				ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
					number := apitest.LatestVersion(t, tour.Database, held.id).Number + 1
					return func(_ *testing.T, _ *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
						expected := []createProofExpectedEvent{
							createProofEventFields("artifact.version", held.owner, map[string]any{"artifact_id": held.id, "version.number": number, "version.named": true}),
							createProofEventFields("suggestion.accepted", held.owner, map[string]any{"id": request.Path["id"], "resolved": true, "suggestion.accepted": true, "suggestion.replace_with": suggestion.with}),
						}
						if suggestion.restores {
							return slices.Insert(expected, 0, createProofCarriedEvent(held, number, createProofTextRestored))
						}
						expected = slices.Insert(expected, 0, createProofEventFields("comment.anchor_refreshed", held.owner, map[string]any{
							"id": request.Path["id"], "anchor.artifact_id": held.id, "anchor.quote": suggestion.quote, "anchor.orphaned": false,
							"anchor.block_id": nil, "cleared_block_id": block, "orphaned_before": false,
						}))
						return append(expected, createProofBlockAskEvent(rows, held.owner, held.id))
					}
				},
			})
		}
	}
	return fixtures
}

func sessionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, version := range []string{"/api/v1", "/api/v2"} {
		reply := map[string]string{"/api/v1": "/comments/{id}/reply", "/api/v2": "/comments/{id}/replies"}[version]
		fixtures = append(fixtures,
			createProofFixture{
				Route: "POST " + version + "/issues", Variant: "spec-with-a-question-block-by-a-session", Status: http.StatusCreated,
				Stores: map[string]int{"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1, "asks": 1, "ask_followers": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					return tour, testserver.TourRequest{As: testserver.TourBearer("agent-token"), Body: map[string]any{
						"project": tour.Project(t), "title": "Rollout " + uuid.NewString(), "spec": "# Rollout\n\n" + apitest.TourQuestionBlock, "actor": createProofSession,
					}}
				},
				ExpectEvents: func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
					return func(t *testing.T, first *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
						answer := createProofAnswer(t, first)
						key, document := createProofAnswerID(t, answer, "key"), createProofAnswerID(t, answer, "primary_artifact_id")
						return []createProofExpectedEvent{
							createProofEventFields("issue.created", "issue:"+key, map[string]any{"key": key, "primary_artifact_id": document}),
							createProofBlockAskEvent(rows, "issue:"+key, document),
						}
					}
				},
			},
			createProofFixture{
				Route: "POST " + version + "/issues", Variant: "waits-for-an-issue-in-a-component", Status: http.StatusCreated,
				Stores: map[string]int{"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1, "issue_links": 1, "issue_component_members": 1},
				Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					component, blocker := createProofComponentTour(t)
					return component, testserver.TourRequest{As: testserver.TourPerson("alice"), Body: map[string]any{
						"project": createProofArchitectureProject, "title": "Rollout " + uuid.NewString(), "needs": []string{blocker.Key},
						"components": map[string]any{"mode": "explicit", "ids": []string{"keyed-import"}},
					}}
				},
			},
			createProofFixture{
				Route: "POST " + version + "/artifacts/{id}/asks", Variant: "opened-by-a-session", Status: http.StatusCreated,
				Stores: map[string]int{"asks": 1, "ask_followers": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					return tour, testserver.TourRequest{Path: map[string]string{"id": tour.Document(t)}, As: testserver.TourBearer("agent-token"),
						Body: map[string]any{"question": "Which branch should ship?", "actor": createProofSession}}
				},
			},
			createProofFixture{
				Route: "POST " + version + "/artifacts/{id}/comments", Variant: "mentions-a-session", Status: http.StatusCreated,
				Stores:      map[string]int{"comments": 1, "comment_mentions": 1, "comment_deliveries": 1, "delivery_intents": 1},
				ReplayMoves: []string{"deliveries"},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					return tour, testserver.TourRequest{Path: map[string]string{"id": tour.Document(t)}, As: testserver.TourPerson("alice"),
						Body: map[string]any{"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:" + apitest.TourRecipient}}}}
				},
				ExpectEvents: func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
					return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
						id, owner := createProofAnswerID(t, createProofAnswer(t, first), "id"), "artifact:"+request.Path["id"]
						return []createProofExpectedEvent{
							createProofEventFields("comment.created", owner, map[string]any{"id": id, "body": "Can this ship?", "author.kind": "user", "author.id": "alice", "artifact_id": request.Path["id"], "issue_key": nil}),
							createProofReceipt("comment.delivery", owner, id, "session:"+apitest.TourRecipient, "steer", apitest.TourRecipient, 1),
						}
					}
				},
			},
		)
		for _, under := range []struct {
			route, member string
			setup         func(*testing.T, *testserver.RouteTour) (map[string]string, string, string)
		}{
			{"/issues/{key}/comments", "issue_key", func(t *testing.T, tour *testserver.RouteTour) (map[string]string, string, string) {
				issue := tour.Issue(t)
				return map[string]string{"key": issue.Key}, "issue:" + issue.Key, tour.Ask(t, issue)
			}},
			{"/artifacts/{id}/comments", "artifact_id", func(t *testing.T, tour *testserver.RouteTour) (map[string]string, string, string) {
				document := tour.Document(t)
				ask := apitest.DecodeBody[model.Ask](t, apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks",
					map[string]any{"question": "Which branch should ship?"}, http.StatusCreated)).ID
				return map[string]string{"id": document}, "artifact:" + document, ask
			}},
		} {
			fixtures = append(fixtures, createProofFixture{
				Route: "POST " + version + under.route, Variant: "under-an-ask-by-a-session", Status: http.StatusCreated,
				Stores: map[string]int{"comments": 1, "ask_followers": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					path, _, ask := under.setup(t, tour)
					return tour, testserver.TourRequest{Path: path, As: testserver.TourBearer("agent-token"), Body: map[string]any{"body": "The release branch.", "ask_id": ask, "actor": createProofSession}}
				},
				ExpectEvents: func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
					return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
						owner, held := "issue:"+request.Path["key"], request.Path["key"]
						if under.member == "artifact_id" {
							owner, held = "artifact:"+request.Path["id"], request.Path["id"]
						}
						return []createProofExpectedEvent{createProofEventFields("comment.created", owner, map[string]any{
							"id": createProofAnswerID(t, createProofAnswer(t, first), "id"), "body": "The release branch.", "author.kind": "session", "author.id": apitest.TourRecipient,
							"ask_id": request.Body.(map[string]any)["ask_id"], under.member: held,
						})}
					}
				},
			})
		}
		fixtures = append(fixtures, createProofFixture{
			Route: "POST " + version + reply, Variant: "under-an-ask-by-a-session", Status: http.StatusCreated,
			Stores: map[string]int{"comments": 1, "ask_followers": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := tour.Issue(t)
				comment := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
					"body": "Which branch?", "ask_id": tour.Ask(t, issue), "mentions": []map[string]any{{"target": "session:" + apitest.TourRecipient}}, "delivery": "btw",
				}, "alice")
				testserver.SettledCommentDeliveries(t, tour.Database, comment.ID)
				return tour, testserver.TourRequest{Path: map[string]string{"id": comment.ID}, As: testserver.TourBearer("agent-token"),
					Body: map[string]any{"actor": createProofSession, "attempt": 1, "body": "The release branch."}}
			},
			ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
				comment, err := api.ServerLoadCommentForTest(createProofEventServer(t, tour), t.Context(), tour.Database.Pool, request.Path["id"])
				if err != nil {
					t.Fatal(err)
				}
				return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
					return []createProofExpectedEvent{createProofEventFields("comment.answered", "issue:"+core.DerefForTest(comment.IssueKey), map[string]any{
						"id": createProofAnswerID(t, createProofAnswer(t, first), "id"), "body": "The release branch.", "author.kind": "session", "author.id": apitest.TourRecipient,
						"ask_id": core.DerefForTest(comment.AskID), "answers": comment.ID, "issue_key": core.DerefForTest(comment.IssueKey),
					})}
				}
			},
		}, createProofFixture{
			Route: "POST " + version + "/artifacts/{id}/approval-requests", Variant: "requested-by-a-session", Status: http.StatusCreated,
			Stores: map[string]int{"asks": 1, "ask_followers": 1}, Acknowledgement: createProofFreshApprovalAck,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				return tour, testserver.TourRequest{Path: map[string]string{"id": tour.Issue(t).Document}, As: testserver.TourBearer("agent-token"),
					Body: map[string]any{"summary": "The rollout as it stands.", "actor": createProofSession}}
			},
		})
	}
	return fixtures
}
