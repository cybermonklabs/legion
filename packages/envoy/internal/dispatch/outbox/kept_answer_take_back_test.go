package outbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestATakeBackReachesTheSessionThatTookAKeptAnswer(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name string
		late bool
	}{
		{name: "receipt before take-back"},
		{name: "receipt after take-back", late: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			requireKeptAnswerTakeBack(t, scenario.late)
		})
	}
}

func requireKeptAnswerTakeBack(t *testing.T, late bool) {
	t.Helper()
	const (
		issue   = "T-1"
		role    = "kept-answer-reviewer"
		former  = "ses_kept_answer_former"
		current = "ses_kept_answer_current"
		token   = "kept-answer-test-token"
	)
	ctx := t.Context()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, issue, new("role:"+role))
	alice := model.Actor{Kind: "user", ID: "alice"}
	asker := model.Actor{Kind: "session", ID: "ses_kept_answer_asker"}
	ask := model.Ask{IssueKey: new(issue), Author: asker, Question: "Which region goes first?", State: "answered"}
	ask.ID = seedAsk(t, rig.database, issue, asker, ask.Question)
	answer := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("East first."), At: fixtureTime}
	ask.Answer = &answer
	answered := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "ask.answered", Actor: alice, Payload: answeredPayload(ask),
	})
	outbox := holding(t, rig.depsJudgedBy(roleresolution.Windows{Now: time.Now}))
	scan := func() {
		t.Helper()
		if result := outbox.scan(ctx, unfenced{}); result.failed || result.fenced || result.natsLost {
			t.Fatalf("the outbox scan failed: %+v", result)
		}
	}
	readNotices := func() {
		t.Helper()
		if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
			t.Fatal("the kept-copy notice pass failed")
		}
	}
	copies := func(session string, eventID int64) int {
		t.Helper()
		count := 0
		for _, stored := range storedOn(t, rig.client, contracts.LegacyAgentSubject(session)) {
			if envelopeOf(t, stored).SourceEventID == fmt.Sprint(eventID) {
				count++
			}
		}
		return count
	}
	scan()
	kept := keptLane(t, rig.client, role)
	if len(kept) != 1 || envelopeOf(t, kept[0]).SourceEventID != fmt.Sprint(answered.ID) || publishedAt(t, rig.database, answered.ID) == nil {
		t.Fatalf("want the published answer %d on the unheld role's kept lane, got %+v", answered.ID, kept)
	}
	if got := copies(former, answered.ID); got != 0 {
		t.Fatalf("the answer already reached the future holder %d times", got)
	}

	listener := listenertest.Start(t, listenertest.Options{Binary: onceProgram(t, "envoy-listener", "listener"), NATSURL: rig.url, MachineID: "kept-answer-listener", Token: token})
	showWhenFailed(t, "the kept-answer listener", listener.Process)
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	post := func(path string, body any) {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, listener.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		status, reply, err := answerOf(client, request)
		if err != nil || status/100 != 2 {
			t.Fatalf("%s returned %d %s (%v)", path, status, reply, err)
		}
	}
	claim := func(session string) {
		post("/v1/interests/subscribe", listenerwire.SubscribeRequest{
			SessionID: session, SelfSubscribed: true, Topics: []string{},
			Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "kept-answer-test"},
		})
		post("/v1/roles/set", listenerwire.RoleSetRequest{SessionID: session, Role: role})
	}
	claim(former)
	testwait.Eventually(t, "the listener to hand the kept answer to the former holder and advance the cursor", func() bool {
		cursor, err := rig.client.ReadKeptRoleCursor(testwait.Context(t), role)
		return err == nil && cursor.Cursor.Kept >= kept[0].Sequence && copies(former, answered.ID) == 1
	})
	rig.release(t, role, former)
	claim(current)
	if got := rig.roleClaim(t, role).HolderSessionID; got != current {
		t.Fatalf("role %s names %q, want %q", role, got, current)
	}
	if !late {
		readNotices()
	}

	ask.State, ask.Answer = "open", nil
	opened := model.NewAskOpenedEventPayload(ask, model.ReferenceChanges{}, "")
	opened.WithdrawnAnswer = &answer
	withdrawn := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "ask.opened", Actor: alice, Payload: opened,
	})
	scan()
	if got := copies(current, withdrawn.ID); got != 1 || publishedAt(t, rig.database, withdrawn.ID) == nil {
		t.Fatalf("the published take-back reached the current holder %d times, want once", got)
	}
	if late {
		if got := copies(former, withdrawn.ID); got != 0 {
			t.Fatalf("the take-back reached the former holder %d times before the receipt was read", got)
		}
		readNotices()
	}
	readNotices()
	if got := copies(former, withdrawn.ID); got != 1 {
		t.Fatalf("the take-back reached the former holder %d times, want once", got)
	}
}
