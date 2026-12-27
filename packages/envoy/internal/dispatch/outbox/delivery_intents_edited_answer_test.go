package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func agentWrite(t *testing.T, rig *relayRig, method, path, session string, body map[string]any) {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s %s: %v", method, path, err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK && response.Code != http.StatusCreated {
		t.Fatalf("%s %s by %s: status=%d body=%s", method, path, session, response.Code, response.Body.String())
	}
}

func projectDocument(t *testing.T, rig *relayRig) string {
	t.Helper()
	created := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/projects/TT/artifacts",
		map[string]any{"name": "Runbook", "content": "# Runbook\n\nStep one.\n"})
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &answer); err != nil || created.Code != http.StatusCreated || answer.Artifact.ID == "" {
		t.Fatalf("create the project's document: status=%d body=%s: %v", created.Code, created.Body.String(), err)
	}
	return answer.Artifact.ID
}

func mentionOn(t *testing.T, rig *relayRig, comments, body, session string) string {
	t.Helper()
	return createdID(t, "the comment "+body, dispatchAs(t, rig.handler, http.MethodPost, comments,
		map[string]any{"body": body, "mentions": []map[string]any{{"target": "session:" + session}}}))
}

func answeredMention(t *testing.T, rig *relayRig, comments, session string) string {
	t.Helper()
	question := mentionOn(t, rig, comments, "Is step one right?", session)
	agentWrite(t, rig, http.MethodPost, "/api/v1/comments/"+question+"/reply", session,
		map[string]any{"attempt": 1, "body": "Step one is right."})
	var answer string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select reply_id::text from comment_deliveries where comment_id = $1 and attempt = 1
	`, question).Scan(&answer); err != nil {
		t.Fatalf("read the answer to %s: %v", question, err)
	}
	return answer
}

func ageIntent(t *testing.T, rig *relayRig, id string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update delivery_intents set created_at = created_at - interval '1 day' where id = $1
	`, id); err != nil {
		t.Fatalf("move the commit of the intent %s a day back: %v", id, err)
	}
}

func requireOnlySent(t *testing.T, rig *relayRig, session string, intent model.DeliveryIntent) {
	t.Helper()
	if sends := sendsOnLane(rig.listener.lanes.of(session)); !slices.Equal(sends, []string{sendOf(intent.DedupeID)}) {
		t.Fatalf("%s's subject holds the sends %v, want the later mention's alone, once", session, sends)
	}
}

// The answer route appends a comment.answered and no comment.created. A build that could not
// build the frame of such a comment's mention left its intent pending, its event backed off and
// every later copy of that owner to the session waiting. The relay sends what is inside its day,
// ends what is past it, and the later mention follows in both cases.
func TestAMentionAnEditAddsToAnAnswerHoldsNoLaterMention(t *testing.T) {
	t.Parallel()
	const answerer, named = "s-answers", "s-named"
	for _, onDocument := range []bool{false, true} {
		for _, pastItsDay := range []bool{false, true} {
			name := "on an issue"
			if onDocument {
				name = "on a project's document"
			}
			if pastItsDay {
				name += ", past its day"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newRelayRig(t, newStandInListener(t, map[string]string{answerer: answersStored, named: answersStored}, nil))
				comments := "/api/v1/issues/" + relayIssue + "/comments"
				if onDocument {
					comments = "/api/v1/artifacts/" + projectDocument(t, rig) + "/comments"
				}
				answer := answeredMention(t, rig, comments, answerer)
				agentWrite(t, rig, http.MethodPatch, "/api/v1/comments/"+answer, answerer,
					map[string]any{"body": "Step one is right. [named](dispatch://agent/" + named + ") wrote it."})
				later := mentionOn(t, rig, comments, "And step two?", named)
				added := requireCommittedIntents(t, rig.database, answer, 1)[0]
				next := requireCommittedIntents(t, rig.database, later, 1)[0]
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update events set attempt_count = 1, next_attempt_at = now(), publish_error = 'no rows in result set' where id = $1
				`, *added.EventID); err != nil {
					t.Fatalf("back the edit's event off as a build that could not send it left it: %v", err)
				}
				if pastItsDay {
					ageIntent(t, rig, added.ID)
				}

				rig.runRelay(t, nil)

				settled := awaitIntentSettled(t, rig.database, added.ID)
				awaitIntentSettled(t, rig.database, next.ID)
				waitFor(t, "the edit's event to be published", func() bool { return publishedAt(t, rig.database, *added.EventID) != nil })
				if receipts := commentReceipts(t, rig.database, answer, "session:"+named, 1); receipts != 1 {
					t.Errorf("the log holds %d receipts of the added mention's attempt, want 1", receipts)
				}
				if !pastItsDay {
					rig.requireSentInOrder(t, named, []model.DeliveryIntent{added, next})
					return
				}
				if settled.State != model.IntentFailed {
					t.Errorf("the added mention past its day settled as %+v, want failed", settled)
				}
				requireOnlySent(t, rig, named, next)
			})
		}
	}
}

// A comment.created whose actor no build can decode stands for whatever a frame needs and never
// gets. Its attempt is tried until its day ends, then fails with its receipt, and the later
// mention that waited is sent.
func TestAMentionWhoseFrameCannotBeBuiltEndsWithItsDay(t *testing.T) {
	t.Parallel()
	const named = "s-named"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{named: answersStored}, nil))
	comments := "/api/v1/issues/" + relayIssue + "/comments"
	comment := createdID(t, "the comment", dispatchAs(t, rig.handler, http.MethodPost, comments, map[string]any{"body": "Nobody yet."}))
	outbox, _ := rig.runRelay(t, nil)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	waitFor(t, "the comment's event to be published", func() bool { return publishedAt(t, rig.database, created) != nil })
	if _, err := rig.database.Pool.Exec(t.Context(), `update events set actor = '{"kind": 5}' where id = $1`, created); err != nil {
		t.Fatalf("leave the comment's event with an actor no build decodes: %v", err)
	}
	if edited := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "[named](dispatch://agent/" + named + ") please look."}); edited.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	added := intentsOfPost(t, rig.database, comment)[0]
	later := mentionOn(t, rig, comments, "And this one?", named)
	waitFor(t, "the edit's event to be backed off", func() bool {
		var tries int
		if err := rig.database.Pool.QueryRow(context.Background(), `select attempt_count from events where id = $1`, *added.EventID).Scan(&tries); err != nil {
			t.Fatalf("read the tries of the edit's event: %v", err)
		}
		return tries > 0
	})
	if sends := rig.listener.allSends(); len(sends) > 0 {
		t.Fatalf("the listener took %v while the first mention's frame could not be built, want nothing", sends)
	}

	ageIntent(t, rig, added.ID)
	outbox.signalIntents()

	if settled := awaitIntentSettled(t, rig.database, added.ID); settled.State != model.IntentFailed {
		t.Fatalf("the mention whose frame cannot be built settled as %+v once its day ended, want failed", settled)
	}
	if receipts := commentReceipts(t, rig.database, comment, "session:"+named, 1); receipts != 1 {
		t.Fatalf("the log holds %d receipts of its attempt, want 1", receipts)
	}
	next := intentsOfPost(t, rig.database, later)[0]
	awaitIntentSettled(t, rig.database, next.ID)
	requireOnlySent(t, rig, named, next)
}
