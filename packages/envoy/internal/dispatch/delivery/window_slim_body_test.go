package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

// slimBodySink takes the envelopes the listener publishes for a GitHub delivery.
type slimBodySink struct {
	mu        sync.Mutex
	published []contracts.Envelope
}

func (s *slimBodySink) PublishEachWithin(_ context.Context, e contracts.Envelope, published func(string, bool, bool)) error {
	s.mu.Lock()
	s.published = append(s.published, e)
	s.mu.Unlock()
	if published != nil {
		published(e.Topic, false, false)
	}
	return nil
}

func (*slimBodySink) MaxPayload(context.Context) (int64, bool) { return 0, false }

func (*slimBodySink) Record(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, nil
}

func (*slimBodySink) RecordSuite(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, nil
}

func (*slimBodySink) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, nil
}

func (*slimBodySink) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cistore.HeldRecord, error) {
	return nil, nil
}

func (*slimBodySink) RecordHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error) {
	return nil, nil
}

func (*slimBodySink) RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cistore.HeldRecord, error) {
	return nil, nil
}

// slimBodyRecorded is a recorded GitHub delivery's body, compacted as GitHub sends it.
func slimBodyRecorded(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded", name))
	if err != nil {
		t.Fatalf("read the recorded delivery %s: %v", name, err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("compact the recorded delivery %s: %v", name, err)
	}
	return compact.Bytes()
}

func slimBodyVariant(t *testing.T, body []byte, change func(map[string]any)) []byte {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	change(decoded)
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// serveSlimBody serves one signed delivery to a listener that publishes bodies, and answers the
// envelopes it published.
func serveSlimBody(t *testing.T, event string, body []byte) []contracts.Envelope {
	t.Helper()
	const secret = "fixture-only"
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", uuid.NewString())
	sink := &slimBodySink{}
	response := httptest.NewRecorder()
	webhook.GitHubHandler(secret, "@legion", "", sink, sink, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithBodies(true))(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("the signed %s delivery failed: %d %s", event, response.Code, response.Body.String())
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return sink.published
}

// TestTheMergeWindowReadsTheSameFactsFromAnOwnEnvelopesCutBody: the merge window reads from the
// github_body of a GitHub delivery's own envelope, cut to the fields it takes, the facts it reads
// from the delivery's whole body: among them a synchronize's previous head, a draft, a dequeue's
// reason, a stack, a fork's deleted head repository, a review's state, and whether a push owes the
// branch's code owners.
func TestTheMergeWindowReadsTheSameFactsFromAnOwnEnvelopesCutBody(t *testing.T) {
	t.Parallel()
	repos := []string{"scrubbed-login-1/Hello-World"}
	opened := slimBodyRecorded(t, "pull_request-opened.json")
	review := slimBodyRecorded(t, "pull_request_review-submitted.json")
	tag := slimBodyRecorded(t, "push.json")
	branchPush := func(forced bool, modified ...any) []byte {
		return slimBodyVariant(t, tag, func(body map[string]any) {
			commit := map[string]any{
				"id": "ec26c3e57ca3a959ca5aad62de7213c562f8c821", "message": "Update the README", "timestamp": "2019-05-15T15:20:30Z",
				"url":    "https://example.invalid/scrubbed-login-1/Hello-World/commit/ec26c3e57ca3a959ca5aad62de7213c562f8c821",
				"author": map[string]any{"name": "scrubbed-login-1"},
				"added":  []any{"docs/guide.md"}, "removed": []any{}, "modified": modified,
			}
			body["ref"], body["created"], body["deleted"], body["forced"] = "refs/heads/main", false, false, forced
			body["after"], body["commits"], body["head_commit"] = commit["id"], []any{commit}, commit
		})
	}
	for _, row := range []struct {
		name, event string
		body        []byte
		want        map[string]string
	}{
		{"a pull request synchronized", "pull_request", slimBodyRecorded(t, "pull_request-synchronize.json"), map[string]string{
			"action": "synchronize", "before": "f95f852bd8fca8fcc58a9a2d6c842781e32a215e", "head_sha": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
		}},
		{"a pull request opened", "pull_request", opened, map[string]string{
			"action": "opened", "number": "2", "state": "open", "draft": "false", "head_ref": "changes", "base_ref": "master",
			"head_repo": "scrubbed-login-1/Hello-World", "additions": "1", "deletions": "1", "changed_files": "1", "sender": "scrubbed-login-1",
			"updated_at": "2019-05-15T15:20:33Z",
		}},
		{"a pull request closed", "pull_request", slimBodyRecorded(t, "pull_request-closed.json"), map[string]string{
			"action": "closed", "state": "closed", "merged": "false",
		}},
		{"a draft layer of a stack dequeued after its fork was deleted", "pull_request", slimBodyVariant(t, opened, func(body map[string]any) {
			pr := body["pull_request"].(map[string]any)
			body["action"], body["reason"] = "dequeued", "MERGE_CONFLICT"
			pr["draft"], pr["stack"] = true, map[string]any{"number": 7, "base": map[string]any{"ref": "layer-1"}}
			pr["head"].(map[string]any)["repo"] = nil
		}), map[string]string{
			"action": "dequeued", "reason": "MERGE_CONFLICT", "draft": "true", "stack_number": "7", "stack_base_ref": "layer-1",
		}},
		{"a review approved", "pull_request_review", slimBodyVariant(t, review, func(body map[string]any) {
			body["review"].(map[string]any)["state"] = "approved"
		}), map[string]string{
			"action": "submitted", "state": "approved", "number": "2", "author": "scrubbed-login-1",
			"commit_id": "ec26c3e57ca3a959ca5aad62de7213c562f8c821", "head_sha": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
		}},
		{"a review that requests changes", "pull_request_review", slimBodyVariant(t, review, func(body map[string]any) {
			body["review"].(map[string]any)["state"] = "changes_requested"
		}), map[string]string{"state": "changes_requested"}},
		{"a push that changes the code owners", "push", branchPush(false, ".github/CODEOWNERS"), map[string]string{
			"ref": "refs/heads/main", "code_owners_owed": "true", contracts.GithubPushForcedField: "false",
		}},
		{"a push that owes the code owners nothing", "push", branchPush(false, "README.md"), map[string]string{
			"ref": "refs/heads/main", "code_owners_owed": "false", contracts.GithubPushForcedField: "false",
			"before": "6113728f27ae82c7b1a177c8d03f9e96e0adf246", "after": "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
		}},
		{"a forced push", "push", branchPush(true, "README.md"), map[string]string{
			"code_owners_owed": "true", contracts.GithubPushForcedField: "true",
		}},
		{"a push of a tag", "push", tag, map[string]string{"ref": "refs/tags/simple-tag", "code_owners_owed": "true"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			own := 0
			for _, envelope := range serveSlimBody(t, row.event, row.body) {
				if contracts.IsGithubBodySubject(envelope.Topic) || envelope.Topic == "notifications.github.repository_cache" {
					continue
				}
				own++
				if envelope.GithubBody == "" || envelope.GithubBodyOmitted != nil {
					t.Fatalf("%s carries %d bytes of body and marker %+v, want a body", envelope.Topic, len(envelope.GithubBody), envelope.GithubBodyOmitted)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
					t.Fatalf("decode the payload on %s: %v", envelope.Topic, err)
				}
				payload := flatPayload(fields)
				got, err := windowSourceOf(repos, &envelope, payload, fields)
				if err != nil {
					t.Fatalf("the merge window reads %s's body: %v", envelope.Topic, err)
				}
				whole := envelope
				whole.GithubBody = string(row.body)
				want, err := windowSourceOf(repos, &whole, payload, fields)
				if err != nil {
					t.Fatalf("the merge window reads the whole delivery on %s: %v", envelope.Topic, err)
				}
				if want.repo == "" || want.p == nil {
					t.Fatalf("the merge window reads nothing from the whole delivery on %s", envelope.Topic)
				}
				for key, value := range row.want {
					if want.p[key] != value {
						t.Errorf("the merge window reads %s = %q from the whole delivery on %s, want %q", key, want.p[key], envelope.Topic, value)
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the merge window reads %v from %s's body, want %v as from the whole delivery", got.p, envelope.Topic, want.p)
				}
			}
			if own == 0 {
				t.Fatal("the delivery published no envelope of its own")
			}
		})
	}
}
