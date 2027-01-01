//go:build testhooks

package routes_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const v1AskBytesDir = "../../testdata/v1-ask-bytes"

var (
	v1UUIDPattern          = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	v1TimePattern          = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z`)
	v1OpenedEventIDPattern = regexp.MustCompile(`"opened_event_id":[0-9]+`)
	v1EventIDsPattern      = regexp.MustCompile(`"event_ids":\[[0-9,]*\]`)
	v1NumberPattern        = regexp.MustCompile(`[0-9]+`)
	v1AgeSecondsPattern    = regexp.MustCompile(`"age_seconds":[0-9]+`)
)

type v1Normalizer struct {
	fixed [][2]string
}

func (n *v1Normalizer) normalize(raw []byte) []byte {
	text := string(raw)
	for _, pair := range n.fixed {
		text = strings.ReplaceAll(text, pair[0], pair[1])
	}
	seen := map[string]string{}
	next := 0
	text = v1UUIDPattern.ReplaceAllStringFunc(text, func(id string) string {
		if place, ok := seen[id]; ok {
			return place
		}
		next++
		place := fmt.Sprintf("<UUID:%d>", next)
		seen[id] = place
		return place
	})
	text = v1TimePattern.ReplaceAllString(text, "<TIME>")
	text = v1OpenedEventIDPattern.ReplaceAllString(text, `"opened_event_id":<EVENT_ID>`)
	text = v1EventIDsPattern.ReplaceAllStringFunc(text, func(ids string) string {
		return v1NumberPattern.ReplaceAllString(ids, "<EVENT_ID>")
	})
	text = v1AgeSecondsPattern.ReplaceAllString(text, `"age_seconds":<AGE>`)
	return []byte(text)
}

// If this test fails because it is brittle, delete it.
func TestTheV1AskAnswersKeepTheirBytes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)

	const spec = "# Spec\n\nThe quiet harbor keeps the boats.\n\n" +
		":::ask{#v1-q1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- Yes: Go.\n- No: Hold.\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "V1BYTES", "V1 ask bytes", spec)
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "v1-q1", "Which transport?")
	blockAsk := apitest.BlockAskID(t, handler, issue.Key, "v1-q1")

	projectDoc := testserver.UploadProjectDocument(t, handler, "V1BYTES", "notes.md", "# Notes\n\nNotes.\n")
	testserver.AwaitSettled(t, database, projectDoc)

	type captured struct {
		file, route string
		body        []byte
	}
	var answers []captured
	record := func(file, route string, got *httptest.ResponseRecorder, want int) {
		t.Helper()
		if got.Code != want {
			t.Fatalf("%s: status=%d body=%s, want %d", route, got.Code, got.Body.String(), want)
		}
		answers = append(answers, captured{file: file, route: route, body: append([]byte(nil), got.Body.Bytes()...)})
	}

	openedAnchored := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which mooring?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"anchor":   map[string]string{"artifact": issue.PrimaryArtifactID, "quote": "quiet harbor"},
		"actor":    apitest.SessionActor(),
	})
	record("write-open.json", "POST /api/v1/issues/{key}/asks", openedAnchored, http.StatusCreated)
	anchoredAsk := apitest.DecodeBody[model.Ask](t, openedAnchored).ID

	openedDoc := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+projectDoc+"/asks", map[string]any{
		"question": "Which ledger?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    apitest.SessionActor(),
	})
	record("write-open-artifact.json", "POST /api/v1/artifacts/{id}/asks", openedDoc, http.StatusCreated)
	docAsk := apitest.DecodeBody[model.Ask](t, openedDoc).ID

	openPlain := func(question string) string {
		t.Helper()
		res := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": question,
			"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
			"actor":    apitest.SessionActor(),
		})
		if res.Code != http.StatusCreated {
			t.Fatalf("open %q: status=%d body=%s", question, res.Code, res.Body.String())
		}
		return apitest.DecodeBody[model.Ask](t, res).ID
	}

	patchedAsk := openPlain("Before patch?")
	patchedRes := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+patchedAsk, map[string]any{
		"question": "After patch?", "actor": apitest.SessionActor(),
	})
	record("write-patch.json", "PATCH /api/v1/asks/{id}", patchedRes, http.StatusOK)
	patchedEditedAt := apitest.DecodeBody[model.Ask](t, patchedRes).EditedAt

	handOnRes := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+patchedAsk+"/asked-of", map[string]any{
		"asked_of": "bob",
	}, "alice")
	record("write-hand-on.json", "PUT /api/v1/asks/{id}/asked-of", handOnRes, http.StatusOK)

	answeredRes := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+patchedAsk+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": "Done.", "expected_edited_at": patchedEditedAt,
	}, "alice")
	record("write-answer.json", "POST /api/v1/asks/{id}/answer", answeredRes, http.StatusOK)

	resolvedAsk := openPlain("Resolve me?")
	resolvedRes := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolvedAsk+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Settled elsewhere.", "actor": apitest.SessionActor(),
	})
	record("write-resolve.json", "POST /api/v1/asks/{id}/resolve", resolvedRes, http.StatusOK)

	declinedAsk := openPlain("Decline me?")
	declinedRes := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+declinedAsk+"/decline", map[string]any{
		"note": "Out of scope.",
	}, "alice")
	record("write-decline.json", "POST /api/v1/asks/{id}/decline", declinedRes, http.StatusOK)

	record("get-ask-block.json", "GET /api/v1/asks/{id} (block)",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+blockAsk, nil, "alice"), http.StatusOK)
	record("get-ask-anchored.json", "GET /api/v1/asks/{id} (anchored)",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+anchoredAsk, nil, "alice"), http.StatusOK)
	record("get-ask-answered.json", "GET /api/v1/asks/{id} (answered)",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+patchedAsk, nil, "alice"), http.StatusOK)
	record("get-issue-asks.json", "GET /api/v1/issues/{key}/asks",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all", nil, "alice"), http.StatusOK)
	record("get-artifact-asks.json", "GET /api/v1/artifacts/{id}/asks",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+projectDoc+"/asks?state=all", nil, "alice"), http.StatusOK)
	record("get-asks-open.json", "GET /api/v1/asks/open",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/open?project=V1BYTES", nil, "alice"), http.StatusOK)
	record("get-references-questions.json", "GET /api/v1/references/questions",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+issue.PrimaryArtifactID, nil, "alice"), http.StatusOK)

	norm := &v1Normalizer{fixed: [][2]string{
		{issue.PrimaryArtifactID, "<SPEC_ID>"},
		{projectDoc, "<PROJECT_DOC_ID>"},
		{blockAsk, "<ASK_BLOCK_ID>"},
		{anchoredAsk, "<ASK_ANCHORED_ID>"},
		{docAsk, "<ASK_DOC_ID>"},
		{patchedAsk, "<ASK_PATCHED_ID>"},
		{resolvedAsk, "<ASK_RESOLVED_ID>"},
		{declinedAsk, "<ASK_DECLINED_ID>"},
		{issue.Key, "<ISSUE_KEY>"},
	}}

	if *apitest.UpdateFixtures {
		if err := os.MkdirAll(v1AskBytesDir, 0o755); err != nil {
			t.Fatalf("make %s: %v", v1AskBytesDir, err)
		}
	}
	for _, answer := range answers {
		t.Run(answer.route, func(t *testing.T) {
			got := norm.normalize(answer.body)
			path := filepath.Join(v1AskBytesDir, answer.file)
			if *apitest.UpdateFixtures {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatalf("write %s: %v", path, err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s for %s: %v", path, answer.route, err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s bytes differ from base golden %s:\ngot:\n%s\nwant:\n%s", answer.route, path, got, want)
			}
		})
	}
}
