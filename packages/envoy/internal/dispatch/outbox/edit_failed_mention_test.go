package outbox

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session that a comment named and that no mention of it reached still gets the comment's edit
// where a rule would otherwise leave it out: it left the thread, or a document alone credits it on
// an issue that another session claims. A session whose mention arrived has no such exemption, and a
// session that no rule leaves out gets the edit beside its mention. The edit's write records its
// recipients where the setting has it record them, and the batch reads those of any other edit. Where
// a mention is still pending as the edit is written or read, its later outcome decides.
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
			{name: "written with no recorded rows while the mentions were pending", unmarked: true, pending: true},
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

// The edit is written with no recorded rows and read while the relay of the mention still answers
// that nothing was sent, after the session left the thread, so nothing but that mention can give the
// session the edit.
func TestAnEditReadWhileItsMentionIsPendingReachesTheSessionOnceWhenTheMentionFails(t *testing.T) {
	t.Parallel()
	const left = "s-edit-left"
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "notifications.agent.>", "_INBOX.>", "$JS.API.>")
	copies := subscribe(t, subscriber, contracts.LegacyAgentSubject(left))
	edits := subscribe(t, subscriber, contracts.LegacyDispatchIssueSubject(relayIssue, "comment.edited"))
	rig := newRelayRig(t, newStandInListener(t, map[string]string{left: answersModeRefused}, nil))
	root := seedThreadComment(t, rig.database, relayIssue, "", model.Actor{Kind: "user", ID: "alice"}, nil)
	seedThreadComment(t, rig.database, relayIssue, "", model.Actor{Kind: "session", ID: left}, &root)
	comment := rig.mention(t, "Which order holds?", map[string]any{"reply_to": root}, "session:"+left)
	mention := requireCommittedIntents(t, rig.database, comment, 1)[0]
	chooseThread(t, rig.database, root, left, false)
	if edit := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Which order holds now?"}); edit.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edit.Code, edit.Body.String())
	}
	edited := eventOfPost(t, rig.database, "comment.edited", comment)

	var relays atomic.Bool
	deps := rig.deps(t)
	deps.Publisher = client
	deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
		if !relays.Load() {
			return model.IntentOutcome{Retry: true, Unsent: true, Error: "the test holds the mention"}, nil
		}
		return rig.relay(ctx, intent, turn, fence)
	}
	t.Cleanup(runOn(t, New(deps)))
	testwait.Receive(t, "the edit on its issue's subject while the mention is pending", edits)
	relays.Store(true)
	if ended := awaitIntentSettled(t, rig.database, mention.ID); ended.State != model.IntentFailed {
		t.Fatalf("the mention of %s settled %s, want %s", left, ended.State, model.IntentFailed)
	}
	waitFor(t, "the comment's edit published", func() bool { return publishedAt(t, rig.database, edited) != nil })

	flushSubscriber(t, subscriber)
	received := 0
	for range len(copies) {
		message := <-copies
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the copy %q: %v", message.Data, err)
		}
		if item.SourceEventID == strconv.FormatInt(edited, 10) {
			received++
		}
	}
	if received != 1 {
		t.Fatalf("%s received the edit %d times, want once: it was read while the mention that then failed was pending", left, received)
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
