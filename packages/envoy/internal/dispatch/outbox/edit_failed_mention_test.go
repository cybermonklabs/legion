package outbox

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A session that a comment named and that no mention of it reached still gets the comment's edit
// where a rule would otherwise leave it out: it left the thread, or a document alone credits it on
// an issue that another session claims. A session whose mention arrived has no such exemption, and a
// session that no rule leaves out gets the edit beside its mention. The edit's write records its
// recipients, and the batch reads those of an edit an older build wrote. Where a mention is still
// pending as the edit is written, its later outcome decides.
func TestAnEditReachesASessionWhoseMentionFailed(t *testing.T) {
	t.Parallel()
	const failed, arrived, member, claimant = "s-edit-failed", "s-edit-arrived", "s-edit-member", "s-edit-claimant"
	alice := model.Actor{Kind: "user", ID: "alice"}
	mentioned := []model.Actor{{Kind: "session", ID: failed}, {Kind: "session", ID: arrived}}
	for _, row := range []struct {
		name string
		// seed prepares the issue. It answers the comment's input beside its body and mentions, and
		// what each session does once those mentions have settled.
		seed func(t *testing.T, rig *relayRig) (input map[string]any, settled func())
		kept string
		want []string
	}{
		{
			name: "after it left the thread",
			seed: func(t *testing.T, rig *relayRig) (map[string]any, func()) {
				root := seedThreadComment(t, rig.database, relayIssue, "", alice, nil)
				for _, session := range append(mentioned, model.Actor{Kind: "session", ID: member}) {
					seedThreadComment(t, rig.database, relayIssue, "", session, &root)
				}
				return map[string]any{"reply_to": root}, func() {
					for _, session := range mentioned {
						chooseThread(t, rig.database, root, session.ID, false)
					}
				}
			},
			kept: member,
			want: []string{failed, member},
		},
		{
			name: "on an issue another session claims",
			seed: func(t *testing.T, rig *relayRig) (map[string]any, func()) {
				claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
				document := uploadCreditedDocument(t, rig, mentioned)
				return map[string]any{"anchor": map[string]any{"artifact": document, "quote": "order"}}, func() {}
			},
			kept: claimant,
			want: []string{claimant, failed},
		},
	} {
		for _, reading := range []struct {
			name              string
			unmarked, pending bool
		}{
			{name: "as its write recorded"},
			{name: "with no recorded rows", unmarked: true},
			{name: "written while the mentions were pending", pending: true},
		} {
			t.Run(row.name+", "+reading.name, func(t *testing.T) {
				t.Parallel()
				listener := newStandInListener(t, map[string]string{failed: answersModeRefused, arrived: answersStored, row.kept: answersStored}, nil)
				rig := newRelayRig(t, listener)
				if !reading.unmarked {
					rig.broker.RecordRecipients()
				}
				input, settled := row.seed(t, rig)
				comment := rig.mention(t, "Which order holds?", input, "session:"+failed, "session:"+arrived, "session:"+row.kept)
				intents := requireCommittedIntents(t, rig.database, comment, 3)
				awaitMentions := func() {
					for _, intent := range intents {
						ended := awaitIntentSettled(t, rig.database, intent.ID)
						if want := map[string]string{failed: model.IntentFailed, arrived: model.IntentSent, row.kept: model.IntentSent}[ended.Addressee]; ended.State != want {
							t.Fatalf("the intent of %s settled %s, want %s", ended.Addressee, ended.State, want)
						}
					}
				}
				if !reading.pending {
					stop := runOn(t, New(rig.deps(t)))
					awaitMentions()
					stop()
				}
				settled()

				edit := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Which order holds now?"})
				if edit.Code != http.StatusOK {
					t.Fatalf("edit the comment: status=%d body=%s", edit.Code, edit.Body.String())
				}
				edited := eventOfPost(t, rig.database, "comment.edited", comment)
				t.Cleanup(runOn(t, New(rig.deps(t))))
				awaitMentions()
				waitFor(t, "the comment's edit published", func() bool { return publishedAt(t, rig.database, edited) != nil })

				var want []string
				for _, session := range row.want {
					want = append(want, contracts.LegacyAgentSubject(session))
				}
				destinations, _ := publishedDestinations(t, rig.database, edited)
				if got := agentTopics(destinations); !slices.Equal(got, want) {
					t.Fatalf("the edit reached %v, want %v: the session whose mention failed, not the one whose mention arrived, and %s, which no rule leaves out", got, want, row.kept)
				}
			})
		}
	}
}

// uploadCreditedDocument uploads a document to the rig's issue and credits its one version to
// authors, as their own writes would leave it.
func uploadCreditedDocument(t *testing.T, rig *relayRig, authors []model.Actor) string {
	t.Helper()
	uploaded := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/artifacts",
		map[string]any{"name": "notes.md", "content": "# Notes\n\nThe order the publisher keeps.\n"})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the issue's document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the upload's answer %s: %v", uploaded.Body.String(), err)
	}
	credits, err := json.Marshal(authors)
	if err != nil {
		t.Fatalf("encode the document's authors: %v", err)
	}
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update artifact_versions set authors = $2 where artifact_id = $1`, answer.Artifact.ID, credits); err != nil {
		t.Fatalf("credit the issue's document: %v", err)
	}
	return answer.Artifact.ID
}
