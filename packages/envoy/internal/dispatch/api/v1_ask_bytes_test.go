package api

// v1_ask_bytes_test.go verifies that every /api/v1 ask read, every /api/v1 ask write answer and
// GET /api/v1/references/questions with no tag keep their wire bytes. The goldens under
// testdata/v1-ask-bytes/ were written by this test with -update; putting scope_artifact_id on
// model.Ask fails it, naming each route whose bytes moved. Each ask read's golden carries
// question_document, the document the reader's read names for the ask's text, which no write
// answer carries. A write answer's golden holds its bytes with the write_recipients member after
// them, which the recipients layer adds to every write's answer (write_recipients.go).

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

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const v1AskBytesDir = "testdata/v1-ask-bytes"

var (
	v1UUIDPattern          = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	v1TimePattern          = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z`)
	v1OpenedEventIDPattern = regexp.MustCompile(`"opened_event_id":[0-9]+`)
	v1EventIDsPattern      = regexp.MustCompile(`"event_ids":\[[0-9,]*\]`)
	v1NumberPattern        = regexp.MustCompile(`[0-9]+`)
	v1AgeSecondsPattern    = regexp.MustCompile(`"age_seconds":[0-9]+`)
)

// v1Normalizer replaces each id, issue key, event id and timestamp in one /api/v1 answer with its
// place, without decoding or re-encoding the JSON, so key order, key presence, whitespace and
// every other byte stay as the route wrote them.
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

func TestTheV1AskAnswersKeepTheirBytes(t *testing.T) {
	t.Parallel()
	handler, database := blockAskHandler(t)

	const spec = "# Spec\n\nThe quiet harbor keeps the boats.\n\n" +
		":::ask{#v1-q1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- Yes: Go.\n- No: Hold.\n:::\n"
	issue := createInteractionIssue(t, handler, "V1BYTES", "V1 ask bytes", spec)
	awaitSettled(t, database, issue.PrimaryArtifactID)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "v1-q1", "Which transport?")
	blockAsk := blockAskID(t, handler, issue.Key, "v1-q1")

	projectDoc := uploadProjectDocument(t, handler, "V1BYTES", "notes.md", "# Notes\n\nNotes.\n")
	awaitSettled(t, database, projectDoc)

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

	// Writes: open (anchored issue ask and project-document ask), patch, hand-on, answer, resolve, decline.
	openedAnchored := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which mooring?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"anchor":   map[string]string{"artifact": issue.PrimaryArtifactID, "quote": "quiet harbor"},
		"actor":    sessionActor(),
	})
	record("write-open.json", "POST /api/v1/issues/{key}/asks", openedAnchored, http.StatusCreated)
	anchoredAsk := decodeBody[model.Ask](t, openedAnchored).ID

	openedDoc := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+projectDoc+"/asks", map[string]any{
		"question": "Which ledger?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    sessionActor(),
	})
	record("write-open-artifact.json", "POST /api/v1/artifacts/{id}/asks", openedDoc, http.StatusCreated)
	docAsk := decodeBody[model.Ask](t, openedDoc).ID

	openPlain := func(question string) string {
		t.Helper()
		res := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": question,
			"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
			"actor":    sessionActor(),
		})
		if res.Code != http.StatusCreated {
			t.Fatalf("open %q: status=%d body=%s", question, res.Code, res.Body.String())
		}
		return decodeBody[model.Ask](t, res).ID
	}

	patchedAsk := openPlain("Before patch?")
	patchedRes := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+patchedAsk, map[string]any{
		"question": "After patch?", "actor": sessionActor(),
	})
	record("write-patch.json", "PATCH /api/v1/asks/{id}", patchedRes, http.StatusOK)
	patchedEditedAt := decodeBody[model.Ask](t, patchedRes).EditedAt

	handOnRes := dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+patchedAsk+"/asked-of", map[string]any{
		"asked_of": "bob",
	}, "alice")
	record("write-hand-on.json", "PUT /api/v1/asks/{id}/asked-of", handOnRes, http.StatusOK)

	answeredRes := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+patchedAsk+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": "Done.", "expected_edited_at": patchedEditedAt,
	}, "alice")
	record("write-answer.json", "POST /api/v1/asks/{id}/answer", answeredRes, http.StatusOK)

	resolvedAsk := openPlain("Resolve me?")
	resolvedRes := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolvedAsk+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Settled elsewhere.", "actor": sessionActor(),
	})
	record("write-resolve.json", "POST /api/v1/asks/{id}/resolve", resolvedRes, http.StatusOK)

	declinedAsk := openPlain("Decline me?")
	declinedRes := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+declinedAsk+"/decline", map[string]any{
		"note": "Out of scope.",
	}, "alice")
	record("write-decline.json", "POST /api/v1/asks/{id}/decline", declinedRes, http.StatusOK)

	// Reads: single ask (block, anchored, answered), issue asks, artifact asks, open asks, question map with no tag.
	record("get-ask-block.json", "GET /api/v1/asks/{id} (block)",
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+blockAsk, nil, "alice"), http.StatusOK)
	record("get-ask-anchored.json", "GET /api/v1/asks/{id} (anchored)",
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+anchoredAsk, nil, "alice"), http.StatusOK)
	record("get-ask-answered.json", "GET /api/v1/asks/{id} (answered)",
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+patchedAsk, nil, "alice"), http.StatusOK)
	record("get-issue-asks.json", "GET /api/v1/issues/{key}/asks",
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all", nil, "alice"), http.StatusOK)
	record("get-artifact-asks.json", "GET /api/v1/artifacts/{id}/asks",
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+projectDoc+"/asks?state=all", nil, "alice"), http.StatusOK)
	record("get-asks-open.json", "GET /api/v1/asks/open",
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/open?project=V1BYTES", nil, "alice"), http.StatusOK)
	record("get-references-questions.json", "GET /api/v1/references/questions",
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+issue.PrimaryArtifactID, nil, "alice"), http.StatusOK)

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

	if *updateFixtures {
		if err := os.MkdirAll(v1AskBytesDir, 0o755); err != nil {
			t.Fatalf("make %s: %v", v1AskBytesDir, err)
		}
	}
	for _, answer := range answers {
		t.Run(answer.route, func(t *testing.T) {
			got := norm.normalize(answer.body)
			path := filepath.Join(v1AskBytesDir, answer.file)
			if *updateFixtures {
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
