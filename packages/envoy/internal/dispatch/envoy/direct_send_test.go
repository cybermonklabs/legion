package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire"
)

type standInStream struct {
	answers []streamAnswer
	origin  error
	stored  []storedSend
	origins []string
}

type streamAnswer struct {
	ack envoybus.StoredAck
	err error
}

type storedSend struct {
	subject, id, epoch string
	item               listenerwire.Envelope
}

func (s *standInStream) next(send storedSend) (envoybus.StoredAck, error) {
	s.stored = append(s.stored, send)
	answer := s.answers[0]
	if len(s.answers) > 1 {
		s.answers = s.answers[1:]
	}
	return answer.ack, answer.err
}

func (s *standInStream) PublishStoredAck(_ context.Context, subject string, item listenerwire.Envelope, id string) (envoybus.StoredAck, error) {
	return s.next(storedSend{subject: subject, id: id, item: item})
}

func (s *standInStream) PublishDirectSend(_ context.Context, subject string, item listenerwire.Envelope, id string, send listenerwire.DirectSend, epoch string) (envoybus.StoredAck, error) {
	return s.next(storedSend{subject: subject, id: id, epoch: fmt.Sprintf("%s for attempt %d of %s", epoch, send.Attempt, send.MessageID), item: item})
}

func (s *standInStream) RecordDirectSendOrigin(_ context.Context, attempt envoybus.DirectSendAttempt, publication envoybus.DirectSendPublication, ack envoybus.StoredAck) error {
	s.origins = append(s.origins, fmt.Sprintf("%s %s/%d at %s:%d under %s", attempt.Session, attempt.Message, attempt.Attempt, publication.StreamID, ack.Sequence, publication.Epoch))
	return s.origin
}

func TestDirectSendActsOnEachAnswer(t *testing.T) {
	t.Parallel()
	const target, project = "ses_target", "INFRA"
	outcome := func(word string) listenerwire.SendsResolveAnswer {
		return listenerwire.SendsResolveAnswer{Outcome: word}
	}
	words := func(word, text string) listenerwire.SendsResolveAnswer {
		return listenerwire.SendsResolveAnswer{Outcome: word, Error: text}
	}
	connected, stored := outcome(listenerwire.DispatchOutcomeConnected), streamAnswer{ack: envoybus.StoredAck{Sequence: 7}}
	proven := listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeConnected, DirectSend: &listenerwire.DirectSendReceiver{Epoch: "epoch-1", StreamID: "stream-1"}}
	person := &listenerwire.DirectSend{MessageID: "m-1", Attempt: 2}
	retried := []error{ErrUnavailable, ErrUnreachable}
	for _, row := range []struct {
		name   string
		target string
		change func(*SendInput)
		answer listenerwire.SendsResolveAnswer
		failed error
		stream []streamAnswer

		stored, asked int
		want          SendResult
		is            []error
		text          string
		final         bool
		origin        string
		smallCopy     bool
	}{
		{name: "connected", answer: connected, stored: 1, asked: 1, want: SendResult{State: SendStateConnected}},
		{name: "no_receiver", answer: outcome(listenerwire.DispatchOutcomeNoReceiver), stored: 1, asked: 1, want: SendResult{State: listenerwire.SendNoReceiver}},
		{name: "connected, and the stream holds it already", answer: connected, stream: []streamAnswer{{ack: envoybus.StoredAck{Sequence: 3, Duplicate: true}}}, stored: 1, asked: 1, want: SendResult{State: SendStateConnected, Duplicate: true}},
		{name: "stopped", answer: outcome(listenerwire.DispatchOutcomeStopped), stored: 1, asked: 1, want: SendResult{State: SendStateStopped}},
		{name: "stopped, for a session that is connected only", change: func(s *SendInput) { s.ConnectedOnly = true }, answer: outcome(listenerwire.DispatchOutcomeStopped), asked: 1, text: "the session is stopped", final: true},
		{name: "handed_off", answer: outcome(listenerwire.DispatchOutcomeHandedOff), asked: 1},
		{name: "unknown", answer: words(listenerwire.DispatchOutcomeUnknown, "no live session ses_target"), asked: 1, is: []error{ErrNotFound}, text: "no live session ses_target"},
		{name: "refused", answer: words(listenerwire.DispatchOutcomeRefused, "the session does not take steer"), asked: 1, text: "the session does not take steer", final: true},
		{name: "outside_projects", change: func(s *SendInput) { s.Private = true }, answer: outcome(listenerwire.DispatchOutcomeOutsideProjects), asked: 1, is: []error{ErrOutsideProjects}, text: "outside_projects", final: true},
		{name: "ErrUnavailable", failed: &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableBusy, Err: errors.New("busy")}, asked: 1, is: retried},
		{name: "ErrMayHaveActed", failed: &envoybus.ErrMayHaveActed{Err: context.DeadlineExceeded}, asked: 1, is: append(retried, ErrReceiptTimeout)},
		{name: "ErrBadRequest", failed: &envoybus.ErrBadRequest{Words: "the source dispatch is refused"}, asked: 2, text: "the source dispatch is refused", final: true},
		{name: "a request past the server's limit", failed: envoybus.ErrTooLarge, asked: 2, is: []error{ErrTooLarge}, final: true},
		{name: "a copy that is too large for the stream, and a small one that fits", answer: connected, stream: []streamAnswer{{err: envoybus.ErrTooLarge}, stored}, stored: 2, asked: 2, want: SendResult{State: SendStateConnected}, smallCopy: true},
		{name: "no acknowledgement", answer: connected, stream: []streamAnswer{{err: envoybus.ErrUnacknowledged}}, stored: 1, asked: 1, is: append(retried, ErrStoreUnconfirmed)},
		{name: "no acknowledgement of the first try, and the second refused as too large", answer: connected, stream: []streamAnswer{{err: fmt.Errorf("%w, and then: %w", envoybus.ErrUnacknowledged, envoybus.ErrTooLarge)}}, stored: 1, asked: 1, is: append(retried, ErrStoreUnconfirmed)},
		{name: "an earlier try that is still being stored", answer: connected, stream: []streamAnswer{{err: envoybus.ErrPublicationInProcess}}, stored: 1, asked: 1, is: append(retried, ErrStoreUnconfirmed)},
		{name: "a full stream", answer: connected, stream: []streamAnswer{{err: envoybus.ErrStreamFull}}, stored: 1, asked: 1, is: retried},
		{name: "a refused right", answer: connected, stream: []streamAnswer{{err: envoybus.ErrPublishDenied}}, stored: 1, asked: 1, is: retried},
		{name: "a key that is no publication id", answer: connected, stream: []streamAnswer{{err: envoybus.ErrPublicationID}}, stored: 1, asked: 1, is: []error{envoybus.ErrPublicationID}, final: true},
		{name: "a direct message whose receiver proves its first handling", change: func(s *SendInput) { s.DirectSend = person }, answer: proven, stored: 1, asked: 1, want: SendResult{State: SendStateConnected}, origin: "ses_target m-1/2 at stream-1:7 under epoch-1"},
		{name: "a direct message whose receiver proves nothing", change: func(s *SendInput) { s.DirectSend = person }, answer: connected, stored: 1, asked: 1, want: SendResult{State: SendStateConnected}},
		{name: "an id with a dot", target: "INFRA.victim", final: true},
		{name: "an id with a star", target: "a*b", final: true},
		{name: "an id with a >", target: "a>b", final: true},
		{name: "an id with a space", target: "has space", final: true},
		{name: "past its limit", change: func(s *SendInput) { s.LimitPassed = func() bool { return true } }, is: []error{ErrSendLimit}, final: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs logtest.Buffer
			sessions := &standInSessions{resolve: func(listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error) {
				return row.answer, row.failed
			}}
			stream := &standInStream{answers: append(row.stream, stored)[:max(1, len(row.stream))]}
			direct := NewDirect(New("", withLogger(slog.New(slog.NewTextHandler(&logs, nil)))), sessions, stream)
			frame := json.RawMessage(`{"event":{"type":"message.created","payload":{"body":"the whole text"}},"delivery":{"attempt":1,"mode":"steer"}}`)
			input := SendInput{TargetSession: target, Message: "the text", Payload: frame, IdempotencyKey: "m-1:session:ses_target:steer", Project: project}
			if row.target != "" {
				input.TargetSession = row.target
			}
			if row.change != nil {
				row.change(&input)
			}

			sent, err := direct.Send(t.Context(), input)

			if len(sessions.resolved) != row.asked || len(stream.stored) != row.stored {
				t.Fatalf("the endpoint was asked %d times and %d messages were stored (%v), want %d and %d", len(sessions.resolved), len(stream.stored), err, row.asked, row.stored)
			}
			for _, kind := range row.is {
				if !errors.Is(err, kind) {
					t.Errorf("err = %v, want it to be %v", err, kind)
				}
			}
			if failed := row.final || row.is != nil; (err != nil) != failed || failed && !strings.Contains(err.Error(), row.text) {
				t.Errorf("err = %v, want one: %t, with %q", err, failed, row.text)
			}
			if row.final && (errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) || strings.HasPrefix(err.Error(), "envoy listener: ") && !errors.Is(err, ErrTooLarge)) {
				t.Errorf("err = %v, which a delivery tries again, want a final refusal", err)
			}
			for _, request := range sessions.resolved {
				if request.Subject != "notifications.dispatch.agent.INFRA.ses_target" || request.SessionID != target || request.Envelope.Topic != "notifications.agent.INFRA.ses_target" ||
					request.Envelope.Source != "dispatch" || request.Envelope.DedupeKey != "agent.ses_target.m-1:session:ses_target:steer" ||
					(request.Project != nil) != input.Private || request.Project != nil && *request.Project != project || request.Handoff == input.ConnectedOnly {
					t.Errorf("the endpoint was asked %+v", request)
				}
			}
			for index, held := range stream.stored {
				if request := sessions.resolved[index]; held.subject != request.Subject || held.item.EventID != request.Envelope.EventID ||
					held.id != envoybus.SessionSendMsgID(held.item, target) || held.epoch != "" && row.origin == "" {
					t.Errorf("the stream was given %+v after the request %+v", held, request)
				}
			}
			if last := len(stream.stored) - 1; last >= 0 && strings.Contains(stream.stored[last].item.Payload, `"payload_omitted":true`) != row.smallCopy {
				t.Errorf("the last copy carries the payload %s, want the small one: %t", stream.stored[last].item.Payload, row.smallCopy)
			}
			if err == nil {
				if sent.EnvelopeID == "" || sent.Recipient != target {
					t.Errorf("the send answered %+v, want it to name its envelope and %s", sent, target)
				}
				sent.EnvelopeID, sent.Recipient = "", ""
				if sent != row.want {
					t.Errorf("the send answered %+v, want %+v", sent, row.want)
				}
			}
			if told := strings.Join(stream.origins, ", "); told != row.origin {
				t.Errorf("the recorded origins are %q, want %q", told, row.origin)
			}
		})
	}
}

func TestDirectDirectoryUsesListenerForTaskApprovalReceipts(t *testing.T) {
	t.Parallel()
	const target, key, event = "ses_worker", "design-news:binding:spec@1", "original-approval"
	methods := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode notice call: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != sendRoute || request.TargetSession != target || request.IdempotencyKey != key ||
			(r.Method == http.MethodPost && (request.Handoff == nil || *request.Handoff)) {
			t.Errorf("notice used %s %s with %+v, want a call pinned to %s under %s", r.Method, r.URL.Path, request, target, key)
		}
		select {
		case methods <- r.Method:
		default:
			t.Errorf("unexpected extra notice request %s", r.Method)
		}
		if err := json.NewEncoder(w).Encode(listenerwire.SendResponse{
			Envelope:  listenerwire.Envelope{EventID: event, DedupeKey: "agent." + target + "." + key},
			Recipient: target,
			Duplicate: r.Method == http.MethodPut, State: listenerwire.SendConnected,
		}); err != nil {
			t.Errorf("encode notice receipt: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	sessions := &standInSessions{resolve: func(listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error) {
		return listenerwire.SendsResolveAnswer{}, errors.New("approval used the native send")
	}}
	direct := NewDirect(New(server.URL, sendIdentity(t)), sessions, nil)
	input := SendInput{TargetSession: target, IdempotencyKey: key, Message: "Review the approved design.",
		ApprovalNotice: true, LimitPassed: func() bool { return false }}
	sent, err := direct.Send(t.Context(), input)
	if err != nil || sent.EnvelopeID != event || sent.Recipient != target {
		t.Fatalf("send = %+v, %v, want receipt %s for %s", sent, err, event, target)
	}
	reader, ok := any(direct).(interface {
		ReadTaskNoticeReceipt(context.Context, SendInput) (string, error)
	})
	if !ok {
		t.Fatal("the direct directory cannot read the listener's approval receipt")
	}
	got, err := reader.ReadTaskNoticeReceipt(t.Context(), input)
	if err != nil || got != event {
		t.Fatalf("receipt = %q, %v, want %s", got, err, event)
	}
	if len(methods) != 2 || <-methods != http.MethodPost || <-methods != http.MethodPut {
		t.Fatal("want one listener POST and one receipt PUT in order")
	}
}
