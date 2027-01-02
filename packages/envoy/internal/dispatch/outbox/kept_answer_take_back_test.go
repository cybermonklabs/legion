package outbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestATakeBackReachesTheSessionThatTookAKeptAnswer(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name    string
		late    bool
		lostAck bool
		standIn bool
	}{
		{name: "receipt before take-back"},
		{name: "receipt after take-back", late: true},
		{name: "listener lost the forward acknowledgement", late: true, lostAck: true},
		{name: "late take-back needs a stand-in", late: true, standIn: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			requireKeptAnswerTakeBack(t, scenario.late, scenario.lostAck, scenario.standIn)
		})
	}
	t.Run("expiry retry delivered the answer", func(t *testing.T) {
		t.Parallel()
		requireDispatchKeptAnswerTakeBack(t, false, false)
	})
	t.Run("expiry retry after take-back", func(t *testing.T) {
		t.Parallel()
		requireDispatchKeptAnswerTakeBack(t, false, true)
	})
	t.Run("outbox lost the inline handover acknowledgement", func(t *testing.T) {
		t.Parallel()
		requireDispatchKeptAnswerTakeBack(t, true, false)
	})
}

func requireKeptAnswerTakeBack(t *testing.T, late, lostAck, standIn bool) {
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
	deps := rig.depsJudgedBy(roleresolution.Windows{Now: time.Now})
	if standIn {
		deps.Publisher = standInOnlyPublisher{Publisher: deps.Publisher, target: contracts.LegacyAgentSubject(former)}
	}
	outbox := holding(t, deps)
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
		return keptAnswerCopies(t, rig, session, eventID)
	}
	scan()
	kept := keptLane(t, rig.client, role)
	if len(kept) != 1 || envelopeOf(t, kept[0]).SourceEventID != fmt.Sprint(answered.ID) || publishedAt(t, rig.database, answered.ID) == nil {
		t.Fatalf("want the published answer %d on the unheld role's kept lane, got %+v", answered.ID, kept)
	}
	if got := copies(former, answered.ID); got != 0 {
		t.Fatalf("the answer already reached the future holder %d times", got)
	}

	listenerURL := rig.url
	var proxy *testnats.Proxy
	if lostAck {
		proxy = testnats.StartProxy(t, rig.url)
		listenerURL = proxy.URL()
	}
	listener := listenertest.Start(t, listenertest.Options{Binary: onceProgram(t, "envoy-listener", "listener"), NATSURL: listenerURL, MachineID: "kept-answer-listener", Token: token})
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
	if lostAck {
		forward := proxy.Withhold(contracts.LegacyAgentSubject(former), fmt.Sprintf(`"source_event_id":%q`, fmt.Sprint(answered.ID)))
		defer forward.Release()
		claim(former)
		testwait.Receive(t, "the listener to publish the forward", forward.Held())
		answer := proxy.WithholdDelivery("", `"stream":"`+bus.Stream+`"`)
		t.Cleanup(answer.Drop)
		forward.Release()
		testwait.Receive(t, "JetStream to acknowledge storage with the reply held", answer.Held())
		if got := copies(former, answered.ID); got != 1 {
			t.Fatalf("the stream stored the answer for the former holder %d times, want once", got)
		}
	} else {
		claim(former)
		testwait.Eventually(t, "the listener to hand the kept answer to the former holder and advance the cursor", func() bool {
			cursor, err := rig.client.ReadKeptRoleCursor(testwait.Context(t), role)
			return err == nil && cursor.Cursor.Kept >= kept[0].Sequence && copies(former, answered.ID) == 1
		})
	}
	rig.release(t, role, former)
	claim(current)
	if lostAck {
		if err := listener.Cmd.Process.Kill(); err != nil {
			t.Fatalf("stop the listener while its acknowledgement is withheld: %v", err)
		}
		testwait.Receive(t, "the listener to stop", listener.Exited)
		cursor, err := rig.client.ReadKeptRoleCursor(ctx, role)
		if err != nil || cursor.Cursor.Kept >= kept[0].Sequence {
			t.Fatalf("the stopped listener recorded the forward as confirmed: %+v (%v)", cursor, err)
		}
	}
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
		t.Fatalf("the take-back reached the former holder %d times, want once (recorded answer holder: %q)",
			got, roleHolders(t, rig.database, answered.ID)[role])
	}
	if standIn {
		for _, stored := range storedOn(t, rig.client, contracts.LegacyAgentSubject(former)) {
			copy := envelopeOf(t, stored)
			if copy.SourceEventID == fmt.Sprint(withdrawn.ID) && !isTakeBackStandIn(copy) {
				t.Fatalf("the late take-back arrived without the stand-in marker and withdrawn answer: %+v", copy)
			}
		}
	}

	notices := storedOn(t, rig.client, bus.KeptAnswerForwardSubject)
	if len(notices) != 1 {
		t.Fatalf("the kept answer has %d forward notices, want one", len(notices))
	}
	invalid := append(bytes.Clone(notices[0].Data[:len(notices[0].Data)-1]), `,"ignored":"\u0000"}`...)
	bad, err := rig.client.PublishRetained(ctx, bus.KeptAnswerForwardSubject, invalid, "invalid-kept-answer-notice")
	if err != nil || bad.Sequence <= notices[0].Sequence {
		t.Fatalf("store a notice that PostgreSQL cannot represent as JSON text: %+v (%v)", bad, err)
	}
	replayed, err := rig.client.PublishRetained(ctx, bus.KeptAnswerForwardSubject, notices[0].Data, "replayed-kept-answer-notice")
	if err != nil || replayed.Sequence <= bad.Sequence {
		t.Fatalf("store the identical receipt at a different sequence: %+v (%v)", replayed, err)
	}
	readNotices()
	var cursor uint64
	var holders []string
	if err := rig.database.Pool.QueryRow(ctx, `select answer_forward_sequence from outbox_kept_expiry_cursor`).Scan(&cursor); err != nil || cursor != replayed.Sequence {
		t.Fatalf("the receipt cursor is %d (%v), want the replay's sequence %d", cursor, err, replayed.Sequence)
	}
	if err := rig.database.Pool.QueryRow(ctx, `
		select holders from event_recipients where event_id = $1 and addressee_kind = 'role' and addressee = $2
	`, answered.ID, role).Scan(&holders); err != nil || !slices.Equal(holders, []string{former}) {
		t.Fatalf("replaying the receipt recorded holders %v (%v), want [%s]", holders, err, former)
	}
	if got := copies(former, withdrawn.ID); got != 1 {
		t.Fatalf("after replaying the receipt, the former holder has %d take-back copies, want once", got)
	}
}

func keptAnswerCopies(t *testing.T, rig *roleRig, session string, eventID int64) int {
	t.Helper()
	source := fmt.Sprint(eventID)
	count := 0
	for _, stored := range storedOn(t, rig.client, contracts.LegacyAgentSubject(session)) {
		if envelopeOf(t, stored).SourceEventID == source {
			count++
		}
	}
	return count
}

func requireDispatchKeptAnswerTakeBack(t *testing.T, lostAck, lateExpiry bool) {
	t.Helper()
	const (
		issue   = "T-1"
		role    = "expired-answer-reviewer"
		former  = "ses_expired_answer_former"
		current = "ses_expired_answer_current"
	)
	ctx := t.Context()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, issue, new("role:"+role))
	alice := model.Actor{Kind: "user", ID: "alice"}
	asker := model.Actor{Kind: "session", ID: "ses_expired_answer_asker"}
	ask := model.Ask{IssueKey: new(issue), Author: asker, Question: "Which region goes first?", State: "answered"}
	ask.ID = seedAsk(t, rig.database, issue, asker, ask.Question)
	answer := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("East first."), At: fixtureTime}
	ask.Answer = &answer
	answered := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "ask.answered", Actor: alice, Payload: answeredPayload(ask),
	})
	takeBack := func() model.Event {
		t.Helper()
		rig.claim(t, role, current, roleresolution.SessionEntry{SelfSubscribed: true})
		ask.State, ask.Answer = "open", nil
		opened := model.NewAskOpenedEventPayload(ask, model.ReferenceChanges{}, "")
		opened.WithdrawnAnswer = &answer
		return appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new(issue), Type: "ask.opened", Actor: alice, Payload: opened,
		})
	}
	deps := rig.deps()
	claimed := make(chan error, 1)
	if lostAck {
		publisher := noInlineForwardAck{Publisher: rig.client, target: contracts.LegacyAgentSubject(former)}
		deps.Publisher = claimedUnderTheKeep(publisher, func() {
			claimed <- rig.claimUnder(role, former, roleresolution.SessionEntry{SelfSubscribed: true})
		})
		deps.clock = roleRigNow
	}
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	kept := keptLane(t, rig.client, role)
	if len(kept) != 1 {
		t.Fatalf("want one kept answer, got %+v", kept)
	}
	var withdrawn model.Event
	if lostAck {
		if err := testwait.Receive(t, "the claim made while keeping the answer", claimed); err != nil {
			t.Fatal(err)
		}
		if got := roleHolders(t, rig.database, answered.ID)[role]; got != "" {
			t.Fatalf("the batch recorded holder %s despite the missing forward acknowledgement", got)
		}
	} else {
		if got := keptAnswerCopies(t, rig, former, answered.ID); got != 0 {
			t.Fatalf("want no answer before the expiry, got %d copies", got)
		}
		if lateExpiry {
			withdrawn = takeBack()
			outbox.scan(ctx, unfenced{})
			if got := keptAnswerCopies(t, rig, current, withdrawn.ID); got != 1 || publishedAt(t, rig.database, withdrawn.ID) == nil {
				t.Fatalf("before expiry, the published take-back reached the current holder %d times, want once", got)
			}
			rig.release(t, role, current)
		}
		rig.claim(t, role, former, roleresolution.SessionEntry{SelfSubscribed: true})
		expire(t, rig.client, role, kept[0])
		if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
			t.Fatal("the expiry pass failed")
		}
		rows := expiryRows(t, rig.database, answered.ID, role)
		if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != "forwarded" {
			t.Fatalf("the outbox did not settle the expired answer as forwarded: %+v", rows)
		}
	}
	if got := keptAnswerCopies(t, rig, former, answered.ID); got != 1 || publishedAt(t, rig.database, answered.ID) == nil {
		t.Fatalf("the outbox published %d copies of the answer to the former holder, want one", got)
	}
	if !lateExpiry {
		rig.release(t, role, former)
		withdrawn = takeBack()
		outbox.scan(ctx, unfenced{})
	}
	if got := keptAnswerCopies(t, rig, current, withdrawn.ID); got != 1 || publishedAt(t, rig.database, withdrawn.ID) == nil {
		t.Fatalf("the published take-back reached the current holder %d times, want once", got)
	}
	if lostAck {
		if got := keptAnswerCopies(t, rig, former, withdrawn.ID); got != 0 {
			t.Fatalf("the outbox sent %d copies of the take-back before verifying the unacknowledged forward", got)
		}
		if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
			t.Fatal("the kept-copy notice pass failed")
		}
	}
	if got := keptAnswerCopies(t, rig, former, withdrawn.ID); got != 1 {
		t.Fatalf("the take-back reached the former outbox handover holder %d times, want once (recorded answer holder: %q)",
			got, roleHolders(t, rig.database, answered.ID)[role])
	}
}

type noInlineForwardAck struct {
	Publisher
	target string
}

func (p noInlineForwardAck) WindowUntil(deadline func() time.Time) bus.Sender {
	return noInlineForwardAckWindow{Sender: p.Publisher.WindowUntil(deadline), target: p.target}
}

type noInlineForwardAckWindow struct {
	bus.Sender
	target string
}

func (w noInlineForwardAckWindow) Request(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan error {
	reply := w.Sender.Request(subject, item, opts)
	if subject != w.target {
		return reply
	}
	err := <-reply
	if err == nil {
		err = bus.ErrNotAcknowledged
	}
	return answered(err)
}

type standInOnlyPublisher struct {
	Publisher
	target string
}

func (p standInOnlyPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return standInOnlyWindow{Sender: p.Publisher.WindowUntil(deadline), target: p.target}
}

type standInOnlyWindow struct {
	bus.Sender
	target string
}

func (w standInOnlyWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if item.Topic == w.target && !isTakeBackStandIn(item) {
		return answered(bus.ErrRefused)
	}
	return w.Sender.PublishAsync(item)
}

func isTakeBackStandIn(item contracts.Envelope) bool {
	var frame struct {
		Payload struct {
			Omitted   bool             `json:"payload_omitted"`
			Withdrawn *model.AskAnswer `json:"withdrawn_answer"`
		} `json:"payload"`
	}
	return json.Unmarshal([]byte(item.Payload), &frame) == nil && frame.Payload.Omitted &&
		frame.Payload.Withdrawn != nil && frame.Payload.Withdrawn.Text != nil && *frame.Payload.Withdrawn.Text == "East first."
}
